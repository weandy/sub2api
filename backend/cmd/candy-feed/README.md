# 糖果题实测与外部运维接口

## 模型美元预算（迁移 259 起）

在账号管理的「糖果题 · 受控实测」中设置独立预算。以发送许可的北京时间归属日计，全站每天最多授权 10 美元，默认常规与手测共用 7 美元，异常复测可使用剩余预算。离线仿真、历史回执和影子采购上限仍使用人民币。升级时旧计划暂停，重新预检、保存、手动诊断通过且管理员启用后才可定时发送。

默认身份 `account` 跟随固定账号，binding 留空。OpenAI 兼容 API Key 支持直连 Chat 和 Responses，OAuth 支持 Responses 和账号绑定的有效代理。API Key 可选 `dedicated`，需要专用凭据与有效授权。两种模式都使用最终映射模型的标准价，倍率 1，计入推理档位与实际可计用量。账号倍率和自定义成本规则只用于估算。用户余额、用户账单及供应商现金支出由各自系统管理。

发送前按固定请求体（最多 1024 字节）、2048 输入 Token 预算和计划输出上限预留，使用同一份价格快照向上取整到微美元。仅明确未发出的许可可全额释放。用量缺失、流中断或进程中断按预留结算，无法校准。若上游注入额外上下文或超出输出约定，已知费用可能超过预留，按真实用量记账并暂停涉事计划，需重新校准。回滚程序前先停止实测、等在途归零并保留新版账本。

## 外部 OPS 关联

受信作业可只读查询 `candy_probe_attempts` 中 `currency='USD' AND sent_at IS NOT NULL` 的账号、时间、correlation、issuer、subject_ref、upstream_hash、usage、price_version、actual、account_micros 和 cost_status。correlation 对应 X-Client-Request-Id。按 UTF-8 计算 SHA-256(issuer + NUL + subject_ref + NUL + 上游请求号) 的小写十六进制，与 upstream_hash 比对，仅采用同身份下的唯一匹配。无法关联时单列待查。actual 为内部模型费用或保守预留，供应商实扣在外部系统单独记录。

`candy-feed` 仍负责供给证据、可选身份授权及旧人民币回执。每次从标准输入接收一个最多 64 KiB 的 JSON 对象。退出码 0 表示已持久化或相同事件已处理。命令不访问上游。

## 信任边界

- 执行身份由本机进程和 PostgreSQL 权限保证。使用专用数据库角色和受保护的连接配置，指定 `PGHOST`、`PGDATABASE`、`PGUSER`、`PGPORT`。仅授权质检表和相应序列。勿把调用权开放给浏览器、供应商或普通运维脚本上传的任意内容。命令本身不验证供应商签名。
- 每个作业固定 `CANDY_FEED_ISSUER`（a6、df 或 oauth）、`CANDY_FEED_ACCOUNT`（账号 ID）、`CANDY_FEED_SUBJECT`（稳定的脱敏计费身份）。A6 作业还要设置 `CANDY_FEED_A6_TOKEN_NAME`，与专用小额测试 Key 的唯一名称一致。上述值由作业配置提供。
- 预检返回 `route`、`request_id_header` 和 `verified_account_at`。API Key 线路需在网关侧挂载只读 JSON 文件，通过 `CANDY_PROBE_KEYS_FILE` 指定。顶层以 binding 为键，值包含 `account_id`、`route_hash`、`issuer`、`subject_ref` 和专用 `token`。账号、路径及身份必须一致。先核验专用 Key 与被测账号的模型、路由池、权限和计价等价。轮换身份或改变价格时使用新 binding。OAuth 仅复用相同授权身份的有效令牌。
- 跟随账号的供给证据使用 issuer=`account` 和 subject=`account/<账号ID>`，只接受 supply。校验账号、计划修订和 evidence。专用身份仍绑定授权的账号快照、路由、issuer、subject 和有效期。旧协议中的 cap_micros 和 feed_until 仅用于兼容，美元实测按模型预留，独立于账单心跳。

## 消息格式

下面的值只演示字段。以下外部消息金额使用人民币微元。event 在来源、身份、账号内唯一，重试原事件需保持内容一致。每次续期或纠错都使用新事件号。

```json
{
  "event": "approval-1",
  "grant": {
    "binding": "route-a-v1",
    "revision": 1,
    "route_hash": "0000000000000000000000000000000000000000000000000000000000000000",
    "price_version": "price-v1",
    "cap_micros": 50000,
    "valid_until": "2026-12-24T12:00:00Z",
    "feed_until": "2026-12-24T11:00:00Z",
    "verified_account_at": "2026-12-24T10:00:00.123456Z"
  }
}
```

实测通过当前版本的预检后保存计划。API Key 的快照时间须精确匹配，OAuth 省略该字段。对账作业成功核验后以递增 revision 重新提交 grant，更新心跳期限与身份快照。心跳期限应短于授权期限，并覆盖请求超时及 5 秒余量。撤销为终态，即使撤销先到也会阻止迟到的授权。

```json
{"event":"retire-2","revoke":{"binding":"route-a-v1","revision":2}}
```

### 影子调度的供给证据

在「糖果题 · 受控实测 → 影子调度」按源账号启用采样。默认关闭，开启后默认采样 10%，只模拟普通直连文本转发。跳过 User-Agent 以 upstream-ops 开头的巡检请求。每次转发尝试独立计数，故障转移可能产生多条记录。后台每 5 秒刷新本节点快照，超过 15 秒停采。队列上限 256 条，拥塞、写入失败和设置版本变化会丢弃采样。界面显示本节点自启动以来的累计丢弃数。明细保留 30 天。

「假设降智演练」与实际事件使用同一采样和候选顺序。演练只跳过三错事件的存在性和时间判断，保留其他准入检查。演练不会生成异常事件或发起上游请求。已验证覆盖率以通过准入的演练次数除以全部演练样本。只有保留会话或未知结果时显示空值。空闲候选只统计可评估转发路径上有明确负载、零排队且满足空闲槽位要求的其他账号。实测关闭或证据缺失时，可用此指标观察调度结构，质量准入结论仍待验证。

受信作业为源账号和每个备用分别提供以下消息。按上面的身份规则，使用当前计划 ID、修订号与 evidence。version 在同一修订内递增，measured_at 不得回退，证据有效期最长 24 小时。domain 是经过核实的故障域稳定代号，统一小写，只有确认相互独立的供应链才能使用不同代号。混合来源无法确认时应停止签发。baseline 代表该模型、推理档位和路径已经人工确认能用糖果题区分异常，discount_verified 代表缓存折扣核账通过。

```json
{
  "event": "supply-1",
  "supply": {
    "plan_id": 1, "revision": 2, "version": 1,
    "evidence": "0000000000000000000000000000000000000000000000000000000000000000",
    "measured_at": "2026-12-24T10:00:00Z", "valid_until": "2026-12-24T11:00:00Z",
    "domain": "source-a", "baseline": true, "discount_verified": true,
    "price_micros": 1000000, "limit_micros": 1200000,
    "market": {"hits": 93000, "total": 100000, "samples": 100},
    "continuation": {"hits": 90500, "total": 100000, "samples": 60}
  }
}
```

price_micros 和 limit_micros 表示相同模型、同一标准用量篮子的含税人民币微元报价和批准上限。作业须统一折算口径并核对各计费分类的价格红线。备用报价须同时满足双方上限。market 与 continuation 分别使用市场准入和真实长上下文续接样本，hits 与 total 为缓存命中和可缓存输入 token 数，samples 为独立样本量。排除探测流量。两项各自至少 90%，每项默认至少 30 个样本。

同一账号、分组、公开模型、协议和推理档位的三错事件自确认时起默认有效 30 分钟，备用最近一次常规答对记录独立设置有效期，默认 90 分钟。人工否决、事件关闭和复测通过会在下一次刷新时生效。仅按原调度顺序检查后续最多 16 个候选，默认要求至少一个空闲槽位且无人排队。拟改派仅表示当时的快照通过准入，实际接管、计费及用户体验仍须在后续阶段验证。

### 历史人民币回执兼容（A6）

在既有对账作业取得完整的 `/api/log/self` 消费页后，先按专用测试 Key 名筛选。将单条记录投影到以下字段，送入 `candy-feed a6-row`。仅在成功时将该账单归为降智专项，从客户匹配候选中剔除。失败记录单独待查，禁止靠时间或 token 数推断归属。保留供应方总额核对。此接入点需在外部作业单独启用。

```json
{"type":2,"id":324,"request_id":"example-id","token_name":"example-probe","quota":1234,"other":"{\"channel_ratio_snapshot\":{\"exchange_rate\":6.71}}"}
```

按 `X-Oneapi-Request-Id` 限定身份后精确匹配唯一发送记录。每 500000 quota 折合 1 美元，微元金额按 `ceil(quota × 2 × exchange_rate)` 计算，缺汇率拒绝入账。优先采用 `a6-log-<id>` 作为账单引用。无内部行号时以 `a6-request-` 加请求号的 SHA-256 摘要标识。导入发生在网关保存响应之前时，保留记录稍后重投。

### 历史人民币标准回执和复核

DF 或 OAuth 的受信核账作业提供实扣微元。上游可证明客户端关联号时可附加 `correlation`，对应发送的 `X-Client-Request-Id`。只有上游请求号时必须唯一匹配已记录的回包。网关从原记录读取用途和发送日。

```json
{"event":"statement-1","receipt":{"request_id":"example-id","bill_ref":"bill-1","currency":"CNY","micros":30000}}
```

超时或缺少响应头时，只有已完成、已精确关联并有独立零扣费凭据的请求可以释放预留。此证明不计为自动巡检的校准依据。

```json
{"event":"certificate-1","receipt":{"correlation":"example-correlation","bill_ref":"proof-1","no_charge":true,"currency":"CNY","micros":0}}
```

发生冲突或超额时，全站冻结。核账端在新的权威回执中增加 `resolve_receipt`，填后台异常行的回执 ID，保留原始账单和更正历史。A6 以 `a6` 对象携带 token_name、quota、other 替代 micros。确认原扣款无误时也须重新提供凭证。完成纠偏和涉事授权撤销、结清在途与待核后，管理员可登录后台确认并解除冻结。重新开通计划需重新诊断校准。
