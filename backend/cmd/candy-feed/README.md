# 糖果题实测的授权与对账

`candy-feed` 供独立核账进程调用。每次从标准输入接收一个最多 64 KiB 的 JSON 对象。退出码 0 表示已持久化或相同事件已处理。网关后台按发送许可的北京时间归属日结算。命令不访问上游。账号管理页的「糖果题 · 受控实测」用于配置计划、预算、查看预检及解冻。

## 信任边界

- 执行身份由本机进程和 PostgreSQL 权限保证。使用专用数据库角色和受保护的连接配置，指定 `PGHOST`、`PGDATABASE`、`PGUSER`、`PGPORT`。仅授权质检表和相应序列。勿把调用权开放给浏览器、供应商或普通运维脚本上传的任意内容。命令本身不验证供应商签名。
- 每个作业固定 `CANDY_FEED_ISSUER`（a6、df 或 oauth）、`CANDY_FEED_ACCOUNT`（账号 ID）、`CANDY_FEED_SUBJECT`（稳定的脱敏计费身份）。A6 作业还要设置 `CANDY_FEED_A6_TOKEN_NAME`，与专用小额测试 Key 的唯一名称一致。上述值由作业配置提供。
- 预检返回 `route`、`request_id_header` 和 `verified_account_at`。API Key 线路需在网关侧挂载只读 JSON 文件，通过 `CANDY_PROBE_KEYS_FILE` 指定。顶层以 binding 为键，值包含 `account_id`、`route_hash`、`issuer`、`subject_ref` 和专用 `token`。账号、路径及身份必须一致。先核验专用 Key 与被测账号的模型、路由池、权限和计价等价。轮换身份或改变价格时使用新 binding。OAuth 仅复用相同授权身份的有效令牌。
- 核账端必须能证明费用上界、身份和逐笔账单。余额、倍率、聚合用量或历史均价不足以签发授权。DF 和 OAuth 需先取得可核对的人民币回执或获批的配额折算依据。来源失联时停止续期。上线前以一笔经授权的诊断核实实发、实扣和客户账本分离情况。

## 消息格式

下面的值只演示字段。所有金额使用人民币微元。event 在来源、身份、账号内唯一，重试原事件需保持内容一致。每次续期或纠错都使用新事件号。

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

### A6 消费记录

在既有对账作业取得完整的 `/api/log/self` 消费页后，先按专用测试 Key 名筛选。将单条记录投影到以下字段，送入 `candy-feed a6-row`。仅在成功时将该账单归为降智专项，从客户匹配候选中剔除。失败记录单独待查，禁止靠时间或 token 数推断归属。保留供应方总额核对。此接入点需在外部作业单独启用。

```json
{"type":2,"id":324,"request_id":"example-id","token_name":"example-probe","quota":1234,"other":"{\"channel_ratio_snapshot\":{\"exchange_rate\":6.71}}"}
```

按 `X-Oneapi-Request-Id` 限定身份后精确匹配唯一发送记录。每 500000 quota 折合 1 美元，微元金额按 `ceil(quota × 2 × exchange_rate)` 计算，缺汇率拒绝入账。优先采用 `a6-log-<id>` 作为账单引用。无内部行号时以 `a6-request-` 加请求号的 SHA-256 摘要标识。导入发生在网关保存响应之前时，保留记录稍后重投。

### 标准回执和复核

DF 或 OAuth 的受信核账作业提供实扣微元。上游可证明客户端关联号时可附加 `correlation`，对应发送的 `X-Client-Request-Id`。只有上游请求号时必须唯一匹配已记录的回包。网关从原记录读取用途和发送日。

```json
{"event":"statement-1","receipt":{"request_id":"example-id","bill_ref":"bill-1","currency":"CNY","micros":30000}}
```

超时或缺少响应头时，只有已完成、已精确关联并有独立零扣费凭据的请求可以释放预留。此证明不计为自动巡检的校准依据。

```json
{"event":"certificate-1","receipt":{"correlation":"example-correlation","bill_ref":"proof-1","no_charge":true,"currency":"CNY","micros":0}}
```

发生冲突或超额时，全站冻结。核账端在新的权威回执中增加 `resolve_receipt`，填后台异常行的回执 ID，保留原始账单和更正历史。A6 以 `a6` 对象携带 token_name、quota、other 替代 micros。确认原扣款无误时也须重新提供凭证。完成纠偏和涉事授权撤销、结清在途与待核后，管理员可二次验证解除冻结。重新开通计划需重新诊断校准。
