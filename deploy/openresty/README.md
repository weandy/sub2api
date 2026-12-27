# Responses 请求延迟诊断

仅针对 POST 的 `/v1/responses`、`/responses` 和 `/backend-api/codex/responses`。入口数据覆盖三个路径。完整的分段计时针对 OpenAI HTTP 转发，SSE 事件覆盖原生 Responses 和透传。协议转换、插件接管、非流式请求及提前退出时，部分字段会缺失。WebSocket 升级和子路径在采集范围之外。

## 推理接口上传窗口与实收速率

OVH 两个站点在已有流式代理的 `location ^~ /` 内引入 `inference-upload.inc`，与设置诊断链接的 Responses 子规则并列。片段使用本机 8080 端口，依赖父级的转发头、`proxy_request_buffering off` 和 HTTP/1.1。Chat、Messages、Gemini 等匹配路径使用 512 KiB 请求体缓冲。独立的 `sub2api-perf.conf` 放在 HTTP 诊断配置之后，站点现有日志同层使用 `access_log /path/to/perf.log sub2api_perf buffer=64k flush=5s if=$s2_perf_enabled;`，沿用站点轮转和权限。

启用下文的请求诊断和可信代理后，用 `perf.log.ingress_id` 与应用 `http.access.access_ingress_id` 一对一匹配，跳过缺失和重复。按 `endpoint`、`cdn`、`protocol`（回源协议）及 `tcp_rtt`（微秒）分组。Gemini 路径用 `:model` 占位。`upload_bytes` 是应用读到的解压前实体字节，`upload_ms` 从首次读取到 EOF 或最后一次读取。仅在 `upload_complete=true` 且字节和毫秒均为正时计算 `upload_Bps`（字节/秒）。该速率描述应用从代理收包的过程，代理预读会影响结果。未读包的拒绝请求可能缺失计时。排除 `automation=1` 的探针，分开统计应用状态与入口状态。

## 1. 入口统计

将两个片段放在 OpenResty 可读的目录，例如 `/etc/openresty/sub2api/`。

- 在 `http {}` 内、站点配置之前加入 `include /etc/openresty/sub2api/diagnostics-http.conf;`。
- 在代理站点原有的 `access_log` **同一层级**加入 `include /etc/openresty/sub2api/diagnostics-access.conf;`。子层一旦声明自己的访问日志就会覆盖父层继承。若父层有多个站点共享日志，请在目标站点同时保留原日志指令，核对最终命中的 location。
- 核对日志路径与权限，使用站点实际运行的 OpenResty 二进制和配置执行 `openresty -t`，通过后再按站点流程重载。移除两个 include 并重新检查、重载即可关闭。

默认写入相对安装前缀的 `logs/sub2api-responses.jsonl`，每个匹配请求完成时一条，缓冲 32 KiB，最长每 2 秒刷出。请纳入现有日志轮转。记录编码枚举、协议、状态、边缘节点三字码和长度桶。`request_length` 包括请求行和头，`content_length` 来自声明值，缺失记为 `unknown`。节点码仅作边缘线索。

`request_s` 是代理处理请求的总秒数。`upstream_connect_s`、`upstream_header_s` 和 `upstream_response_s` 分别表示代理连接应用、获取响应头和获取响应的用时，可能包含多次尝试或缺失值。流式转发时收包和上游处理可能重叠。只比较各层自己的时间间隔，无法用总时长相减直接求出客户端上传耗时。

## 2. 应用分段计时

合并到现有配置的 `gateway` 下，按实例加载配置。两个布尔开关默认关闭。以下配置开启计时和结构抽样。只采计时时，将 `request_shape_sampling` 设为 `false`。关闭 `request_diagnostics` 即可停用两项应用采集。代理日志可独立启停。

```yaml
gateway:
  request_diagnostics: true
  request_shape_sampling: true
  large_request_shape_rate: 0.5
```

环境变量依次为 `GATEWAY_REQUEST_DIAGNOSTICS`、`GATEWAY_REQUEST_SHAPE_SAMPLING`、`GATEWAY_LARGE_REQUEST_SHAPE_RATE`。变更后按应用部署流程重启对应实例。

在应用 INFO 日志中筛选 `msg=gateway.responses_diagnostics`。建议用 JSON 格式。诊断事件跳过 Ops 系统日志入库。响应头 `X-Request-ID` 提供旧版 `join_id`。要关联响应头返回前中断的请求，在目标代理已有的 `proxy_set_header` 同层加入以下指令，确认子 location 继承全部头部，且所有到应用的可信入口均覆盖同名客户端头。应用的 `gateway.request_diagnostics_peer` 设置为实际连接的唯一代理 IP（容器内通常看到桥接网关），留空禁用。仅在该直连地址由可信代理独占时启用。

```nginx
proxy_set_header X-Sub2api-Diag-Id $sub2api_diag_ingress;
```

代理生成 32 位十六进制 `ingress_id`，应用读包前取出并移除该头。快照只关联唯一且一致的两侧记录，缺少入口号时兼容旧 UUID。未到达应用的请求保留入口计数。限制诊断日志读取权限，建议明细最多保留 7 天。

| 应用字段 | 口径 |
|---|---|
| `wire_size`、`decoded_size`、`audit_size` | 实际读到的 HTTP 实体、解码后的正文、提交审计时的正文大小桶。读包失败时 `body_error` 为固定分类，前者可能只有部分数据 |
| `durations_ms` | 同一阶段多次执行累计毫秒。缺失表示未观测到，0 也可能表示不足 1 ms |
| `body_read`、`body_assemble`、`body_decode` | 首次真实读取到 EOF 或失败、读完后合并缓冲、已有内容编码的解码。预读回填直接复用 |
| `auth`、`allowlist_scan`、`conflict_scan`、`composite_resolve`、`body_parse`、`body_rewrite` | 鉴权、白名单模型提取、重复字段扫描、合成路由解析、处理器校验解析及主要改写 |
| `security_audit`、`account_audit` | 入口审计和选号后检查的前台耗时，异步任务的后台运行时间另计 |
| `user_slot`、`account_slot`、`user_wait`、`account_wait` | 槽位获取总耗时已包含相应等待分支。等待期间可能发心跳 |
| `billing`、`balance_reserve`、`scheduler` | 资格复查、余额预留、调度选号 |
| `attempts`、`sends` | 保留前 4 次模型 HTTP 发送明细和总次数。`start_ms` 相对应用入口，`elapsed_ms` 到响应头完成或错误。其余间隔相对本次发送 |
| `connect_ms`、`write_ms`、`wait_header_ms` | 获取连接（含池等待）、拿到连接至写完请求、写完至响应头返回。结合 `reused`、`http_major` 和 `connections` 看。提前响应、重复或缺少回调时省略无法计算的阶段 |
| `offsets_ms` | 相对诊断中间件入口的首次事件，包括读包、解码、处理器、审计、转发和下游写入。上游 SSE 的 `first_frame` 取完整数据帧结束，`first_semantic` 沿用语义判断，`first_text`、`first_tool` 分别记录回答文本、函数或自定义工具事件 |
| `first_write`、`first_flush` | 应用首次写入及刷新，可能只是心跳。客户端实际看到文字的时间需客户端计时 |

关联号也出现在常规访问日志中，按可关联的假名化数据管理。代理明细使用受限文件权限和独立轮转，应用日志沿用现有权限与轮转策略。`body_error=memory_budget` 表示网关正文缓冲预算耗尽。异常退出时中间件在栈展开期间记录计时，核对最终 HTTP 状态时以入口统计为准。

## 3. 结构抽样和分析

按解码后的字节数分档，1 MB = 1,000,000 B，右端包含边界。

| 大小 | 结构抽样概率 |
|---|---:|
| ≤ 1 MB | 0.1% |
| 1–5 MB | 0.5% |
| 5–10 MB | 2% |
| > 10 MB | 默认 50%，可用 `large_request_shape_rate` 在 0 到 1 间调整 |

抽中后只扫描已校验的原始 JSON。每实例同时最多 1 次，输入上限 64 MiB，跳过嵌套值的深度上限 64，软截止 25 ms。`shape_status` 为 `ok` 时读取 `shape`，其余按 `busy`、`size`、`depth`、`timeout`、`changed`、`invalid` 统计跳过原因。缺少状态表示未抽中或未进入抽样点。观察 `shape_scan` 和各档完成率，特别留意密集工具历史的超时偏差。

`shape` 只包含指令、文本、内联图片、内联文件、引用、工具定义、工具调用、工具结果、推理及其他类别的数量桶和字节桶。按原始 JSON 值计量，含转义和引号。工具结果内嵌图片计入工具结果。未知数据与外层标点计入其他。日志不含正文、动态键、工具名、URL、用户标识或正文哈希。

应用计时取声明长度、实际收到的实体长度、解码后长度中的最大值。默认抽取 1%，超过 5 MB 抽取 10%，超过 10 MB 全留，至少覆盖全部结构样本。达到 8 秒的主要分段或首输出事件、4xx、5xx、流异常、内容间隔达到 5 秒、单次写出或刷新达到 1 秒、取消、重复发送、正文读取失败和未收完整的请求全留。全局日志级别、重复日志采样和采集器丢弃仍会影响落盘。

分析时按大小、流式标志、重试和结果分组，先统计入口总量、可关联率和结构成功率。计时样本估计总体分布时按 `1/log_rate` 加权，结构样本使用 `1/shape_rate`。先比较 `body_read`、两类排队、审计、`write_ms` 与 `wait_header_ms` 的 P50、P95，再看同档内各结构类别的字节桶。扫描超时和资源不足造成的缺失需要单列，概率权重无法消除这种偏差。

## 4. 收包进度和滚动汇总

`declared_size` 取解码前 Content-Length 大小桶。原始流开始读取后才有 `body_progress`，包含精确接收字节数 `body_received_bytes` 及已收字节 / 声明字节 `body_completion_ratio`（声明长度为正才计算）。`complete` 要求读到 EOF 且已知的正长度相符。读完后解码失败仍属于收齐。预读复用不会重计。

`durations_ms.body_1mb/5mb/10mb/15mb/20mb`（每项均有 `body_` 前缀）从首次读取起算，只记录到达的里程碑。用 `offsets_ms.first_data - read_begin` 观察首批等待。`body_max_gap_ms` 和 `body_stall_1s_count/5s_count/10s_count` 测量相邻两次返回数据的间隔，达到阈值累计计数。末次数据到结束或失败的等待单列 `tail_wait_ms`，零数据时从开始读取算起。上述间隔包括本机调度、内存分配及代理背压，无法单独归因到某一网络段。

`upload_summary.py` 使用 Python 3.11+ 在日志主机运行。传入 `--app-dir`（console 或 JSON 格式的 sub2api.log 及轮转文件）、`--edge-log`（入口 JSONL 路径）和 `--since`（本版本启用时间，带时区）。按日志写入时间统计最近 24 小时，剔除最近 15 秒。定时执行时仅将成功输出原子替换到权限 0600 的本地文件。

入口 `declared_large` 仅看声明长度，非 200 和缺失关联号单列。应用 `large_started` 统计有进度的大包，`incomplete` 也可能来自限额或内存拒绝。分位数和 `complete_200` 采用收齐的应用 HTTP 200，排除已知入口非 200，入口结果未知的子集计入 `app_200_edge_unknown`。未收齐、应用或匹配入口非 200 均在 `failed_uploads` 单独统计收包耗时阈值。节点未匹配为 `unmatched`，匹配但无线索为 `unmarked`。

账号数从同窗口安全审计开始事件在内存去重，成功与失败分别输出总数和达到阈值的账号数，`ge_0s` 为可匹配的大包账号数。跨窗口、提前退出、未审计和缺失日志会降低匹配率，需同时检查 `account_matched`、`complete_200`、`parse_errors` 及统计截止时间。收包期间中断通常早于安全审计，无法推算这些请求的真实账号数。

## 5. 运维看板快照

在日志主机使用 Python 3.11+，将同版本的 `diagnostics_db.py`、`upload_summary.py`、`listener_tcp.py`、`upload_links.py`、`observations.py` 一起部署到快照脚本目录。以单个 systemd 定时器每五分钟串行执行下列命令，按部署替换路径和启用时间。挂载整个数据目录以便应用看到原子替换后的文件。

```sh
python3 -B -E -s diagnostics_db.py \
  --app-dir /app/data/logs --edge-log /var/log/openresty/sub2api-responses.jsonl \
  --since 2026-12-24T09:31:25Z --output /app/data/responses-diagnostics.sqlite
```

应用只读 `$DATA_DIR/responses-diagnostics.sqlite`，默认目录 `/app/data`。快照权限 0600，root 运行时使用应用日志的属主。入口按秒和声明大小聚合。大请求保留状态、节点、阶段及结构桶，用户和账户使用带独立命名空间的 HMAC 标签。密钥保存在同一受限快照，增量更新时沿用。按可关联的敏感数据管理文件及备份。查询权限见 [管理员 API 密钥](../../docs/admin-api-keys.md)。

首次从指定时间与最近七天的较晚者开始，后续复制仍在窗口内的历史，重算上次截止前一小时至当前时间前 15 秒，并向前多读一小时匹配跨边界事件。日志须覆盖回读窗口，长期停机后需检查轮转留存。严重解析错误时保留旧文件。看板展示截止时间、覆盖范围和本次扫描解析错误数，超过 20 分钟未更新会提示。停用定时器后快照保留到手动清理。

管理员从「运维监控 → 请求链路诊断」查看全站三个 Responses 路径。页面独立筛选时间，默认最近 24 小时，最长 7 天，每 5 分钟刷新。可通过 `/admin/ops/diagnostics?user_id=123` 或 `/admin/ops/diagnostics?account_id=123` 打开定向查询。顶部指标始终为全站统计，定向结果显示在下方。

「收包速度」用应用实收字节数除以收包毫秒数再除以 1,000，单位为 MB/s。只计入口 200、唯一关联、收齐且字节数和耗时都为正的大请求。快照只新增速度档位，区间为 `[0,0.5)`、`[0.5,1)`、`[1,2)`、`[2,5)`、`[5,+∞)`。低于 1 MB/s、低于 0.5 MB/s、收包至少 60 秒三组独立统计。用户集中度按各组已关联用户的请求量降序计算，未知用户仅计入请求总量。「回源节点」对各节点单独去重，跨节点的同一用户在全站只算一次。

诊断开启时，未抽中完整计时的请求写一条 `gateway.responses_upload`，包含关联号、状态和 `lifecycle`。成功收齐后附收包毫秒数和整数 kB/s（字节数除以毫秒数向下取整），0 ms 时省略速度。完整计时沿用原采样规则。全尺寸快照按唯一入口、唯一审计关联用户，保留入口 200 的节点、声明大小档、时间、用户与事件标签、耗时和速度。应用 200 且收齐、实收字节和耗时均为正才测速。历史抽样、日志丢失和零毫秒读取会降低覆盖率。

定向查询按节点和声明大小展示收包 P50、速度 P50、零毫秒数量、测速覆盖以及排除该用户后的同档用户中位数。「回源节点」先按用户取中位数，再对用户等权取中位数。小包容易受预缓冲影响，同一节点用户较少时只能描述样本。

升级缺少 uploads 表的快照时沿用原盐和增量窗口，保留旧汇总。源日志覆盖完整保留期时可在一次采集命令中加 `--rebuild` 手动回填。核对失败时保留旧快照。后续定时任务继续使用增量模式，按事件核验已记录的全尺寸计时。长流审计超出回读范围时仅复用同一唯一入口已核验的用户。页面显示全尺寸起点与首次观察到精简计时的时间，节点或大小未知时省略跨用户对照。

大请求由入口声明或唯一匹配的应用声明、实收、解码任一长度超过 10,000,000 字节确认。入口 HTTP 200 为成功，计时和停顿统计要求入口 200 且应用收齐。入口 499 缺少唯一关联时阶段未知，应用孤立样本另计。结构按扫描成功的样本展示原始计数。用户来自审计记录。写入与等响应头仅统计单次发送。上游定向查询还要求网关核实实际发送账户与访问日志账户相同，旧日志缺少核对标记时跳过。收包间隔无法区分用户到边缘与边缘回源两段。

发布前逐秒核对重叠区间的入口分桶，逐条核对大请求的状态、节点、计时、结构及关联标签。入口和孤立记录使用不同命名空间的请求号 HMAC 标签处理去重和迟到入口。如果重读丢失原有记录，保留旧快照，检查日志轮转、挂载和权限后重新运行。

## 全尺寸链路摘要

`lifecycle` 表按唯一匹配的入口记录时间、HMAC 标签、入口及应用状态和白名单指标。旧快照沿用原有增量窗口，升级前的慢样本单独保留在原大包表。以同一窗口的入口总数衡量覆盖。受限日志中的摘要与完整计时共用以下口径。

- 时间偏移以应用入口为零点。单次上游发送提供 `send/header` 偏移及 `write/wait_header` 分段。缺失和 0 毫秒分别处理。
- `first_reasoning` 记录推理文本，`first_visible_output` 记录首文本或工具事件，`first_content_flush` 记录含内容写入后的首次刷新返回，客户端实际收到时间仍未知。首次下游刷新可以早于内容。
- `quality` 保留最后一次 SSE 处理结果，区分 completed、done、incomplete、failed、eof、timeout、canceled、error、non_stream 和 unknown。断开标记取首次检测到下游写失败或取消时已观察到的最后阶段。上游终态与下游断开独立。
- `last_content`、`max_content_gap_ms`、`content_gap_5s_count` 按相邻文本或工具进度计算。`output_tokens_per_second` 取完整流报告的输出 Token（可能含推理）除以首内容至流处理结束秒数，短于 100 ms 或缺少用量时省略。
- `keepalive_count` 统计独立写入的心跳注释，`upstream_keepalive_count` 统计上游 keepalive 数据事件。下游写与刷新累计耗时包含函数执行，单次最大耗时单列。

## 上传曲线与上游负载

升级顺序为快照脚本、OpenResty 的 `diagnostics-http.conf`、应用。先对快照副本运行一次增量发布，检查旧窗口和解析错误。新表 `workloads` 沿用七天保留期、原盐值和重叠验证。历史记录缺少新字段时，按缺失处理。入口模板的 `ingress_generation` 是运维配置代次，本次 v1 对应 OVH 两站点 512 KiB 请求体缓冲。调整入口策略时同步更新模板和采集器代次白名单。先执行 `openresty -t` 再 reload。

- 应用声明或实收超过 10,000,000 字节时记录原始收包曲线。256/512 KB 和 25/50/75/90% 时刻取从开始读到首次跨过阈值的毫秒数。未知长度省略百分比。速度用跨点时实收字节计算，前半段包括首数据等待，后半段和最后 10% 截至最后一笔正读取，仅在收齐时提供。无增量或小于 1 ms 的区间省略。
- 自首笔正读取起，以满一秒后的下一笔正读取关闭窗口，按窗口均速严格低于 500,000 B/s 累计 `slow_ms`，并保留最长连续时长 `longest_slow_ms`。分母 `measured_ms` 只含已关闭窗口。中途停顿可能计入低速，结合相邻正读取间隔桶（50、100、250、1000 ms 为左闭边界）判断。首数据等待和最后等待单列。
- `peer_rtt` 为 OpenResty 在记日志时从 TCP_INFO 取得的直连对端平滑 RTT 桶，单位毫秒。复用连接时多个请求共享这个观测，只能作为回源侧线索。用户到边缘的耗时仍未知。
- 上游负载复用转发结果和已有 HTTP 追踪，成功路径记录固定枚举、Token 桶与下述数值。入口、应用、上游均须为 200，要求唯一访问日志、发送账户核对、一次 HTTP 发送及一次连接、可测等头时间、正输入用量、完整终态且未检测到断开。剔除估算、切换重试、多轮、WS 与返回模型冲突。缓存读取比例以含缓存的总输入为分母，显式零与缺失分开。

## v2 入口与 TCP 观测

先升级五个快照脚本并确认快照正常发布，再切换入口和应用。`network_version=v2` 单独标记网络观测格式，原有缓冲策略代次 `ingress_generation=v1` 保持与历史曲线兼容。回滚应用或入口时保留新版采集器及其定时任务，防止旧脚本发布时丢弃新增表。若已误用旧脚本，先恢复新版采集器，确认七天日志和监听器库覆盖后用 `--rebuild` 回填，并核对保留期及原有观测。

需要 HTTP realip 模块和 Linux TCP_INFO。以 `$realip_remote_addr` 匹配 Cloudflare [IPv4](https://www.cloudflare.com/ips-v4) 和 [IPv6](https://www.cloudflare.com/ips-v6) 清单，只有命中才接受 CF-Ray 的节点提示。定期核对网段。在同一 geo 块中可将经过核实的其他代理专属网段标成 `proxy`。其余对端携带转发声明时归入 `unverified`，无声明归入 `direct`。后者仍可能经由 VPN 或透明代理。旧记录保留原始分组，缺少 v2 观测时不推断路径。

入口日志在请求结束时记录 RTT、RTT 变化量（毫秒，分界为 5、20、50）和连接请求数分桶（1 为 first，更多为 reused）。HTTP/2 并发流共享连接，计数反映日志时刻。HTTP/3 和缺测值按 unknown 处理。快照 `network` 按唯一入口关联，包含可识别的断开请求。用户上传基线另要求入口成功和可信用户关联。

可选的独立采样器要求与 OpenResty 共用网络命名空间，且 Linux 内核与 iproute2 支持 ss 的 sk、TCP_INFO、retrans 和 rcv_ooopack。将 `listener_tcp.py` 与同版 `diagnostics-http.conf` 以 root 所有、只读方式安装到 `/opt/sub2api-listener/`，安装同目录提供的 systemd 单元并执行 `systemctl daemon-reload`、`systemctl enable --now sub2api-listener-tcp.service`。更新网段时同步两份配置并重启采样器。快照任务增加 `--tcp-db /var/lib/sub2api-listener/samples.sqlite`，确保任务可读。停用时先移除该参数，再停用单元。

每 5 秒观察主机全部站点 443 端口的已建立 TCP 连接，只对相邻两次都存在、计数单调的同一内核 socket cookie 求差。地址和 cookie 仅用于内存匹配。按后一次采样所在分钟累计，保留约七天。只覆盖两次采样间可见的部分，短连接、首尾区间、采样失败和重启会造成漏计。没有 HTTP 请求头时，采样器将其余对端统称 other。服务端发包重传和入站乱序用于观察同一时间窗口的网络状况，无法据此判断单个用户上传丢包。

### 单连接与停顿

在同机同网络命名空间部署。生成独立的 32 字节随机二进制文件，仅允许 root 和入口 worker 读取，放在站点目录以外的只读挂载中。给采样器增加 systemd 服务配置 `LoadCredential=link.key:/宿主路径/link.key`，重载单元并重启服务。在两个站点的 Responses 代理 location 内使用下列指令，替换为容器内实际路径。执行配置检查和重载。密钥按 worker 缓存，轮换时同步重启采样器并重载入口，跨轮换的出口会分开统计。

```nginx
set_by_lua_file $sub2api_diag_link /只读路径/diagnostics-link.lua /只读路径/link.key;
```

启用后每秒采集一次，分钟统计的 intervals 随采样频率变化。受限监听库按四元组与 socket 假名保留约三小时，每次最多 512 个连接，每分钟清理至 30 万点内。入口只在直连或已验证 Cloudflare 且客户端地址合法时生成出口假名。按可关联数据管理日志和快照。停用时先移除 set_by_lua_file 并重载，再去掉 LoadCredential 并重启采样器。保留新版快照脚本。

仅完整管理员可查以下新增数据。受限 AdminKey 沿用已有授权。

- `requests[].upload_link` 记录声明或实收超过 10,000,000 字节的前 32 次相邻正读取间隔（至少 1 秒）。offset_ms 相对开始读包，at_bytes 为停顿前累计字节，omitted 为省略数。前后速度按相邻连续读取段计算，排除首读字节、跨停顿间隔与 EOF 等待。durations_near_5s 与 periods_near_5s 分别统计持续时间、相邻开始间距落在 4500～5500 ms 的次数，仅覆盖所列事件。
- tcp 汇总整个读取窗口及各次停顿内完整落入的采样。sampled 表示至少一对间距不超过 1500 ms 的有效点，covered_ms 表示实际采样跨度。point_only 只有离散点，no_sample 表示窗口内无点，ambiguous 表示冲突或回退，unavailable 表示缺少关联条件。queue_max 为内核接收队列峰值，allocated_max、capacity_max 为接收内存占用与上限的独立峰值。received 是采样段内 TCP 收字节增量。高队列提示需检查读取背压，零队列也可能漏掉短时堆积。HTTP/2 可能有共享流，所有指标反映直连对端。
- `users.exit_profiles` 按出口、路径、节点、声明大小、协议及复用状态分组，入口 200 且能关联用户和连接的请求进入分母。p50_MBps 为十进制 MB/s。timelines 为可观测大请求数，stalled 为其中有停顿的请求数。connection_reads 提供最近 100 条有时间线的同用户成功记录。编号仅在本次查询内有效，unknown 表示出口未知。

出口对照最多使用最近 20,000 条符合条件的记录，超出时返回 exit_profiles_truncated。tcp_sampled 统计读取窗口出现有效采样对的请求数，stalls_sampled 统计有有效采样对的停顿次数，covered_stall_ms / listed_stall_ms 表示已列停顿的时间覆盖率。入口结束时刻保守向下取整至秒。出现异常计数或连接冲突后保留 ambiguous，整条请求与各停顿均撤销 TCP 归因。

连接数超过 512 时按 socket 标识排序，每五秒轮移 256 个位置。负载高时保留时长会缩短。监听库 sample_health 保留一天，capture_ms 仅计 ss 耗时，超过 250 ms 整批跳过并标记 discarded，elapsed_ms 包括解析与入库准备。sockets、truncated、saved、failed、oldest_ms 依次表示可解析总数、轮换跳过数、保存点数、采样失败标记和最早保留时间。长流结束时采样可能已过期。

### Visitor and session observations

The full administrator edges response exposes `observations` under the edges tab. Rows group by CDN, node, visitor HTTP/TLS, origin HTTP and the current request's large-body flag. Count HTTP failures separately. Mean read time and slow counts use timed, linked HTTP 200 uploads. Unknown versions are kept separate. Session counts cover verified completed turns and may span multiple rows.

Use one `map_hash_bucket_size 128;` directive in http context and validate the final maps with nginx -t. Install `diagnostics-visitor.conf` next to the site's existing proxy headers **before** enabling edge rules. In the nginx configuration directory, install a private `http.d/sub2api-identity/*.map` with exact entries of the form `"cloudflare:HOST:ZONE_RANDOM_MARKER" cloudflare;` or `"direct:HOST:OTHER_RANDOM_MARKER" dooki;`. Replace placeholders with independent high-entropy values. AxisNow relay peers can use `proxy:HOST:MARKER` mapped to `axisnow` after registering their verified TCP peers. DNS steering alone identifies no relay. Keep these values outside Git and logs. Scope the rules to the participating hosts on every path, set (overwrite) X-S2-Observer, and overwrite X-S2-Visitor-Http and X-S2-Visitor-Tls at Cloudflare with http.request.version and cf.tls_version. Disable the edge rule before removing the origin header filter.

For Dooki, overwrite X-S2-Edge-Id using the request_id token. For authorized visitor exports, pass `--visitor-log /private/visitor.jsonl --link-key /private/sub2api-link.key` to the snapshot publisher. Supply the retained window as NDJSON containing only request_id, protocol and tls (TLSv1.2 or TLSv1.3). Replace the file atomically and expire it with the seven-day window. Only unique edge matches can supply visitor protocol. Without an export the provider remains visible with unknown visitor protocol.

Session comparisons use successful verified single sends, isolated by instance, UTC day, group, user and API key. Slots expire logically after 30 minutes and are evicted on collision or overlap. A change in upstream scheme, host or path counts as a route change. A cache drop means reads from at least 90% to below 50% of input tokens. Factors may co-occur. Repeated bytes count serialized input items shared with the prior turn, limited by occurrence count, divided by current decoded body bytes. Both turns need successful structure sampling and at most 2,048 input items for tool deltas and repetition. Missing measurements are excluded from denominators.

## 访问来源诊断

管理员在「运维监控 → 访问日志 → 来源分析」查看两站的出口地区、网络类型估计、CDN、回源地区、大小分组和收包分位数。查询单个用户时显示该用户独有的出口代号。出口是实际公网访问点，可能属于代理。只比较同一已验证会话内相隔不超过 30 分钟的可信出口，同秒歧义会中止比较。全站和用户级分别使用新权限 ops.diagnostics.sources.read、ops.diagnostics.exits.read，接口为 GET /api/v1/admin/ops/diagnostics/sources 和 /user-sources?user_id=…，支持相对时间 1h、6h、24h、7d、30d、60d。用户级按应用确认的账号关联。收包、首输出和会话指标限能关联专项计时的 Responses 请求。自动化标识基于 UA，仅用于展示筛选。

部署时将 diagnostics-http.conf 和 diagnostics-visitor.conf 与原有可信入口规则一起更新，在两站的所有代理 location 清除专用身份头，X-Sub2api-Visitor 仅传给 Responses POST。两家 CDN 的标记覆盖参与采集的整个主机，Dooki 须用 client_ip 令牌覆盖 X-S2-Client-IP，Cloudflare 从可信节点和专属标记取 CF-Connecting-IP。内部地址头仅由配置中的直连代理配合有效 ingress ID 传入，供用量元数据使用。代理须独占可信地址。日志、密钥与 CDN 标识均按私有文件管理。

1. 按 diagnostics-access.conf 添加独立的 sub2api-sources.jsonl，沿用现有日志目录。预建为 0600。用实际容器名替换 access-sources.logrotate 的占位符，核对站点日志路径及其他轮转器。每天轮转，保留当前及 29 份，延迟一个周期压缩。该策略适用于这里的入口文件，业务用量表按其自身保留策略管理。
2. 在受限 GEO_DIR 放置 ip2region v3 的 ip2region_v4.xdb、ip2region_v6.xdb 及 IPtoASN 的 ip2asn-combined.tsv.gz（命名 asn.gz），执行 python3 source_geo.py "$GEO_DIR" 建索引。数据源 https://github.com/lionsoul2014/ip2region 和 https://iptoasn.com/ 。更新时先在临时目录验证两种地址族再替换，地址查询全部离线。
3. 安装 access-sources.service 为 sub2api-access-sources.service。于 /etc/sub2api-sources.env 设置 SOURCE_SCRIPT、SOURCE_LOG、GEO_DIR、TIMING_DB、SOURCE_DB、LIVE_SINCE（首次采集 Unix 秒）、ACCESS_LOG_DB（DATA_DIR 下的 responses-access.sqlite）。输出为应用 DATA_DIR/responses-sources.sqlite。给原快照单元的 Unit 添加 OnSuccess=sub2api-access-sources.service。先检查语法再重载。
4. 线上从 LIVE_SINCE 开始统计。切换时保留首次采集时间，移除 --backfill，发布时清除来源快照中的旧回填记录。独立的逐请求库保留 30 天，权限 0600。只有入口校验成功且地址与脱敏出口一致才展示完整访客 IP。GET /api/v1/admin/ops/diagnostics/access-log 使用独立敏感权限 ops.diagnostics.access.read，支持 origin、traffic、size、path（规范化前缀）、status（如 429 或 4xx）、region、isp、asn、user_id 和 before 游标。完整 IP 精确筛选用 X-Access-Filter-IP 请求头。受限管理密钥另需 ops.diagnostics.access.users 才能查看和筛选关联账号。具有 access.read 的受限密钥还需该权限才能查询单用户来源和单用户链路汇总，避免通过交叉筛选还原所属账号。traffic 支持 all、ai、user、admin、system、business（ai 与 user）和 automation（自动化 UA），单页 50 条。后续页使用首页返回的 start、end 转为 RFC3339 作为 start_time、end_time，保留原筛选项并将 next 原样传入 before。游标绑定逐请求库，库重建或游标失效返回 409 时刷新。双库构建完成后再逐个替换，第二次替换失败时回退首库。若进程中断导致发布批次不一致，逐请求接口返回 503，重新运行采集服务可恢复。逐请求日志和两类来源统计都支持 host 精确筛选。计时水位断档超过可核对窗口或源快照盐改变会停止发布，恢复原快照后重试，避免错误关联。
5. 采集服务用 --app-dir 读取 http.access 完成日志，按受信直连代理覆盖的入口 ID、时间、方法与状态匹配已认证用户和路由模板。共享管理员密钥、匿名或歧义请求的账号留空。旧版 Responses 仅在成功计时的用户摘要与审计一致时补充账号。全站采集从代理切换时起生效，旧日志保留原覆盖范围。访问库含完整 IP 和用户 ID，来源库仅保留加盐摘要。
6. 每轮重读最近一小时，按入口 ID 幂等更新，原子替换快照。按 UTC 整日归档，60 天后将脱敏明细汇总为出口、地区和流量日表，分别保留至 90、180、365 天。daily 统计入口请求字节和响应正文流量。可通过 systemctl status sub2api-access-sources.service 与 metadata 表检查新鲜度、解析错误。停用时先移除 OnSuccess，再恢复原代理配置、CDN Header 规则及应用版本。


### 上游首字节影响因素

完整管理员在请求链路诊断的“上游首字节”或定向查询上游账号时，可查看 `overview` 和 `upstreams` 的 `wait_factors`。分为全部和严格超过 10,000,000 字节两组。分母为剔除探测后、符合上游负载条件且有 `wait_byte` 的请求，各项分别统计覆盖量、组内中位值、首字节等待 P50/P95 和逐对等待变化中位数。历史缺测留空，0 是有效观测。不同分组的模型和用户构成可能不同，比较用于定位相关性。

- 未缓存输入按总输入减缓存读取，含新写入。计费仍使用原口径。
- Redis 准入时原子返回普通槽和 Live 槽合计（含本次），按相同上游账号关联。无限制和未取得槽位数据时留空。此值反映网关占用，厂商内部队列不可见。
- 同进程同 UTC 日、同组、用户、密钥和会话，比较 30 分钟内上一笔可用请求。等待对照要求账号、模型、返回模型、路由、推理强度、发送及返回档位和流式模式一致。请求和实际推理强度、返回模型和返回档位均须可核验，允许未指定请求档位。请求体增量用解码后字节，重复率按完整 input 项逐次匹配的字节数除以本轮请求体。已有结构样本直接复用，另行开启 `gateway.session_input_scan`（默认关闭）后，允许对有会话标识、未抽中结构样本的原始请求在转发前补扫。须同时开启结构采集，对应大小的采样率须大于零。补扫共用单槽、64 MiB 和 2048 项上限，软截止为 10 ms。重复率以基点表示，非零且不足一个基点时记为 1。输入项指纹仅保存在进程内。重启、槽位冲突、并行请求和超时会减少可比样本。

### 首次输出与收包停顿

完整管理员可在「上游首字节」查看正常完成的流式请求从响应头收齐到创建、处理中、推理、心跳、文本、工具的首次事件，以及首次有效输出至首次内容刷出的时间。只统计在首次文本或工具输出前及该时刻观察到的事件，首帧按完整帧结束算。相邻 SSE 数据行和注释行之间的最长间隔达到 5 秒时，按此前事件的固定类别计数。计时包含网关处理和可能的写阻塞。网关刷出完成后，客户端收到内容仍需网络传输。

跨 10 MB 对照取解码后的字节数。应用记录精确总输入 Token 和按进程、UTC 日期及会话隔离的执行条件标签。采集器重新加盐，仅在内部 SQLite 表 `wait_details` 存储标签、总输入与白名单事件统计。沿用上一节的执行条件，要求同入口域名及路径、相同 CDN 和已知节点、相同回源协议，审计用户和上游账号均须匹配。按入口日志完成秒和事件标签排序，在 1800 秒内向前查找最近的另一档候选。总输入和未缓存 Token 分别最多相差较小值的 10% 和 30%，零仅匹配零。每笔用一次，同组每档保留最近 256 个待配候选并报告超限移除数。差值按大包减小包计算。并发、内容及时间变化仍可能影响首字节。

「收包速度」按入口 HTTP/1.1 对超过 10 MB 的业务请求分类，含失败。单独列出缺失、截断、无停顿和样本不足。对完整时间线，分别检测 ≥1 秒停顿的时长是否集中在 2.4 或 4.8 秒，以及停顿开始间隔是否接近组内下中位数。各项均要求在 ±10% 范围内至少命中 3 次且占比 ≥75%。这些特征不能单独定位用户、代理或 CDN 的责任。

### Responses 业务口径、上游首响应与 CDN 对照

- 同步更新 diagnostics-http.conf 内的 sub2api_automation 和 sub2api_diag 日志字段。upstream-ops、sub2api-route-check、S2-Path-Verify、S2-Upload-Check 支持不区分大小写的完整名称或斜杠版本后缀。UA 是统计标记，不能作为认证依据。专项库保留原始计数，API 在同一只读连接中过滤唯一匹配的探测记录，概览 excluded_probes 给出剔除笔数。访问日志可按系统流量查看。监听器 TCP 计数仍覆盖整台服务器。
- 旧记录缺少标记时默认保留。可在首次切换时使用同目录 sub2api-responses.probe-index，仅写入经既有日志核实的 SHA256(十进制完成秒 + 冒号 + 32 位 ingress_id)，每行一个小写十六进制摘要，权限 0600。只对缺标记记录生效。超过增量窗口的旧记录需在副本执行 --rebuild 并通过重叠校验，索引随历史窗口到期移除。
- 单次发送且写入和响应顺序有效时，wait_header 拆为 wait_byte 与 header_read。首个响应字节可能来自 1xx。旧完整记录由毫秒偏移量推算，存在毫秒取整差异。connect 包含连接池等待与建连，header_to_frame 与 frame_to_visible 仅在事件有序时统计。上游内部执行阶段不可直接观测。
- 完整管理员可在回源节点视图读取 cdn_pairs。只用已识别 CDN、同用户、两侧均 200、正常终态且实收字节和收包时长为正的样本。按 10 MB 为锚点的 1.1 倍等比档和完成时间排序，24 小时内跨 CDN 先进先出一对一配对。逐对变化为 Dooki 收包时间除以 Cloudflare 收包时间再减一，取中位数。首输出独立要求两侧均有计时。用户出口、上游模型与负载仍可能不同。
