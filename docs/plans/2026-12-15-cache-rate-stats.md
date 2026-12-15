# 使用记录单条缓存率与上游账号缓存率统计

日期：2026-12-15。阶段 1 交付物：技术设计、测试样例和实施顺序，不含业务实现。

## 1. 基线、目标与约束

- 工作树：`C:\Users\htuan\.t3\worktrees\sub2api-src\feat-moderation-full-te-e358c6baf1d56ba6`。已确认原工作树干净，在原工作树执行 `git checkout -b feat/cache-rate-stats hotfix/gpt62-cache`。起点为 `hotfix/gpt62-cache` 的 `d0ed6c925b6e3e7833c6a56bc01323df1e0a26ac`（包含 `c165883c5` 同步的 `v0.2.29` 基线），不是原 `feat/moderation-full-text`。
- 已确认的交互稿：`C:\Users\htuan\.t3\userdata\providers\antigravity\9b044b83fce98abb5f4741d127b9cd662cd69ccf9d18ae1957300d3c447065d6\antigravity-acp\brain\fa787b71-3aeb-4f2d-9560-548f3ced8a36\scratch\cache-rate-demo.html`。以关闭「新增标注」的纯净效果为准。玫红/紫色标记、虚线框、角色切换器、诊断示例、导出预览及开关矩阵是演示辅助，不上线。单条需求以本任务确认的规则为准，`ranxi2001/sub2api#413` 只作背景参考。
- **A 是展示开关**：已有使用记录字段足够，前端算一次，表格、Tooltip、Excel/CSV 共用。不是数据权限，关闭不删原始 Token 字段，不改计费、日志写入或使用记录查询。
- **B 是管理员的上游账号统计**：按 `usage_logs.account_id`，不是下游 `api_key_id`、`channel_id`、平台、模型或母账号。所有平台及类型同规则，包括上游 API Key、OAuth、Setup-Token、Bedrock、Vertex 和影子账号。B 不受 A 的任何开关控制；不改渠道监控 V2、路由、调度、配额计算或渠道定价。
- **零迁移**：仅用现有 `settings` KV、`PublicSettings` 和 `usage_logs`。不新增表、列、索引、物化视图、任务、路由、依赖或锁文件，不改 Ent、生成代码、环境配置。列表不加列；弹窗不删卡、不挪图。只在本地开发验证，不推送、不部署、不操作线上数据库。

### 1.1 查验结论与选型

| 基线实况 | 实施决定 |
| --- | --- |
| `UsageTable.vue:250` 的 `#cell-latency` 已有 `flex items-stretch`、健康度竖条和两列网格。两页各自导出，不经后端导出接口。 | 在 `output-tps` 后向同一网格追加一对节点，不增加 `Column`。页面算有效开关，表格接响应式 prop，导出在点击时取快照。 |
| `GetAccountWindowStatsBatch` 不仅由 `GetTodayStatsBatch` 调用，`gateway_scheduling.go:1432` 和 `grok_free_quota_gate.go:300` 也按任意窗口起点调用。 | 在现有今日批量链路内使用专用窄接口和一条替代 SQL。通用查询保留原签名和轻量实现，不按「起点恰为零点」猜调用方，调度请求不承担 AVG 成本。 |
| `AccountsView.vue:329` 已把当前页全量 ID 的 `todayStats` 传给 `AccountUsageCell`。`today_stats` 默认隐藏，`usage` 默认可见。`/usage/batch` 是另一条配额链。 | 在原 `today-stats/batch` 响应加字段，不为两行发请求。所有平台分支结束后只渲染一次，保留原「今日统计」列。 |
| `GetAccountStatsAggregated` 返回 `usagestats.UsageStats`，仅供 `UsageService.GetStatsByAccount`。弹窗真实链路是 `GetStats` → `AccountUsageService.GetAccountUsageStats` → `usageLogRepository.GetAccountUsageStats`。 | 不改、不再调 `GetAccountStatsAggregated`。在真实弹窗的现有 `avgQuery` 同一次扫描算近 60 分钟、今日和报告期，不取每日均值的平均。 |
| 今日批量 Handler 用进程内 30 秒快照，原键只含 ID；Service 的 1 分钟缓存和前端的 5 分钟缓存是配额窗口，不是今日统计。 | 今日快照增加业务日校验，保持原键和 TTL，防止午夜命中昨天。弹窗只取自身 `/stats?days=30`，允许与 30 秒内列表快照有正常的时间差。 |

## 2. 阶段 2 文件清单

以下路径均相对于仓库根。除标为「新增」外均为修改已有文件；测试清单见第 8 节，明确列为只读的文件不动。本阶段仅提交本文件。

| 路径 | 职责 |
| --- | --- |
| `backend/internal/service/domain_constants.go` | 两个 KV 常量 |
| `backend/internal/service/settings_view.go` | `SystemSettings`、`PublicSettings` 字段 |
| `backend/internal/service/setting_parse.go` | 初始化、旧库缺键解析 |
| `backend/internal/service/setting_update.go` | 构造 KV 写入值 |
| `backend/internal/service/setting_public.go` | 公开读取键列表、组装、HTML 注入类型和赋值 |
| `backend/internal/handler/dto/settings.go` | 管理和公开 JSON DTO |
| `backend/internal/handler/admin/setting_handler.go` | 管理 GET 映射 |
| `backend/internal/handler/admin/setting_handler_update.go` | PUT 请求、遗漏合并、回读响应映射 |
| `backend/internal/handler/admin/setting_handler_audit.go` | 两项独立审计 |
| `backend/internal/handler/setting_handler.go` | 公开 GET 映射 |
| `backend/internal/pkg/usagestats/account_stats.go` | 账号缓存率结构与 `AccountStats` |
| `backend/internal/pkg/usagestats/usage_log_types.go` | `AccountUsageSummary` |
| `backend/internal/repository/usage_log_repo_stats.go` | 今日批量 SQL、弹窗 `avgQuery`、扫描与补零 |
| `backend/internal/service/account_usage_service.go` | 今日窄接口、时间快照、`WindowStats` 映射、弹窗参数 |
| `backend/internal/handler/admin/account_handler.go` | 批量快照的业务日校验及弹窗传入同一个时刻 |
| `backend/internal/handler/admin/account_today_stats_cache.go` | 快照负载和业务日判定，不改公共快照缓存 |
| `frontend/src/types/index.ts` | `PublicSettings`、`WindowStats`、`AccountUsageSummary`、缓存率类型 |
| `frontend/src/api/admin/settings.ts` | `SystemSettings`、`UpdateSettingsRequest` |
| `frontend/src/stores/app.ts` | 公开设置兜底对象 |
| `frontend/src/utils/featureFlags.ts` | 双开关注册和纯解析函数 |
| `frontend/src/utils/cacheRate.ts`（新增） | 单条计算、两种格式化、颜色分档，零副作用 |
| `frontend/src/views/admin/SettingsView.vue` | 功能开关卡片、表单默认值和保存载荷 |
| `frontend/src/components/admin/usage/UsageTable.vue` | 第四行与公式 Tooltip |
| `frontend/src/views/admin/UsageView.vue` | 管理视图有效值、Excel |
| `frontend/src/views/user/UsageView.vue` | 用户视图有效值、CSV |
| `frontend/src/views/admin/AccountsView.vue` | 沿用统计分发，补充失败状态与换页集合校验 |
| `frontend/src/components/account/AccountUsageCell.vue` | 统一根节点，配额内容之后插入两行 |
| `frontend/src/components/account/AccountCacheRateRows.vue`（新增） | 账号列表、弹窗共用的缓存率行和双口径浮层 |
| `frontend/src/components/admin/account/AccountStatsModal.vue` | 三张指定卡片追加字段，防过期请求覆盖 |
| `frontend/src/i18n/locales/zh/dashboard.ts`、`frontend/src/i18n/locales/en/dashboard.ts` | `usage` |
| `frontend/src/i18n/locales/zh/admin/settings.ts`、`frontend/src/i18n/locales/en/admin/settings.ts` | `admin.settings.features` |
| `frontend/src/i18n/locales/zh/admin/accounts.ts`、`frontend/src/i18n/locales/en/admin/accounts.ts` | `admin.accounts` |

## 3. A：设置与生效链路

### 3.1 存储和接口

| 常量 | Go 字段 | KV 名及 JSON 标签 | 新装写值 / 缺键有效值 |
| --- | --- | --- | --- |
| `SettingKeyUsageShowCacheRate` | `UsageShowCacheRate` | `usage_show_cache_rate` | `"true"` / `true` |
| `SettingKeyUsageShowCacheRateToUsers` | `UsageShowCacheRateToUsers` | `usage_show_cache_rate_to_users` | `"false"` / `false` |

1. 参照 `SettingKeySubscriptionEnabled` 和 `SettingKeyAllowUserViewErrorRequests`。`InitializeDefaultSettings` 已有注册设置时直接返回，因此**既要写默认 map，也要在读取时兜底**。`GetAllSettings` 经 `settingRepo.GetAll` → `parseSettings`；`GetPublicSettings` 则必须把两个键加入 `GetMultiple(ctx, keys)` 的白名单。两处总开关都用 `!isFalseSettingValue(raw)`（`false/0/off/disabled` 关闭），子开关只认 `raw == "true"`。非法、缺失子值不向用户放开。不做启动回填或额外查询。
2. `service.SystemSettings`、`service.PublicSettings`、`dto.SystemSettings`、`dto.PublicSettings` 及 `service.PublicSettingsInjectionPayload` 分别加两个 `bool`。所有对外字段显式 snake_case，**不加 `omitempty`**。`GET /api/v1/admin/settings` 在 `GetSettings` 的 `dto.SystemSettings` 字面量赋值；`systemSettingsResponseData` 序列化此 DTO，无须再手拼键。
3. `PUT /api/v1/admin/settings` 的 `UpdateSettingsRequest` 用两个 `*bool`；更改 `UpdateSettings` 中构造 `service.SystemSettings` 的位置，用已有 `boolValueOrDefault(req.X, previousSettings.X)`。显式 `false` 不是缺省。`buildSettingKeyByJSONName` 跳过指针，不能光靠反射防止旧客户端清值；对这两项 `req.X == nil` 时还应把对应 KV 键加入现有 `omitted` 集合，避免部分 PUT 把读到的旧快照写回覆盖并发更新。`null` 同省略。不改通用反射或别名表。
4. `buildSystemSettingsUpdates` 两次 `strconv.FormatBool`，走 `UpdateSettingsWithAuthSourceDefaultsOmitting` → `omitted.dropFrom` → `settingRepo.SetMultiple`。`diffSettings` 按 before/after 各自变化追加对应键。PUT 成功后用 `updatedSettings` 补齐第二处 `dto.SystemSettings`，不能只更新 GET。总开关关掉时**保留子开关存储偏好**，不要在后端把它改成两者的与值。
5. `GET /api/v1/settings/public` 的 `SettingHandler.GetPublicSettings` 和 `GetPublicSettingsForInjection` 分别从同一个 `service.PublicSettings` 映射两个原始值。不动注入测试的例外名单。`backend/internal/repository/setting_repo.go` 已通用读写 KV，`backend/internal/server/router.go` 已通过更新回调调用 `backend/internal/web/embed_on.go` 的 `InvalidateCache`，不新增独立设置缓存或定时刷新。`frontend/vite.config.ts` 开发态从公开接口注入，生产态从 HTML 注入，未注入时 `frontend/src/api/auth.ts` 的 `getPublicSettings` 取公开接口，都要测试值而非只测字段名。

### 3.2 前端开关与保存

- `frontend/src/api/admin/settings.ts` 的读取类型用 `boolean`，写入类型为 `?: boolean`；`frontend/src/types/index.ts` 的 `PublicSettings` 两字段可选以兼容旧注入。`frontend/src/stores/app.ts` 的 `fetchPublicSettings` 在「已加载而对象为空」分支补 `true/false`。`frontend/src/main.ts` 的 `initFromInjectedConfig` → `applySettings` 和 `frontend/src/App.vue` 的 API 兜底已共享 `cachedPublicSettings`，不复制到本地存储。`frontend/src/stores/adminSettings.ts` 不是这两个页面的开关来源。
- `FeatureFlags.usageShowCacheRate` 为 `opt-out`，`FeatureFlags.usageShowCacheRateToUsers` 为 `opt-in`，用已有 `defineFlag` 注册。新增纯函数 `resolveUsageCacheRateVisibility(settings, view: 'admin' | 'user')`，返回 `resolveFeatureFlag(settings, FeatureFlags.usageShowCacheRate) && (view === 'admin' || resolveFeatureFlag(settings, FeatureFlags.usageShowCacheRateToUsers))`。由页面明确传视图，不看登录者角色、账号计费列、URL 或其它权限。无需侧栏和路由开关。
- `SettingsView.vue:7130` 的 `activeTab === 'features'` 内，在渠道监控卡片结束后、可用渠道之前放同级 `card`，不嵌入渠道监控的 `v-if`。沿用已有卡片标题、说明、两行 `Toggle`、间距、Teal 和 `dark:` 类。开关用本地化 `aria-label` 和 `data-testid="usage-show-cache-rate"` / `"usage-show-cache-rate-to-users"`，不加演示标记。
- `SettingsForm` 继承 `SystemSettings`，`form` 初始化 `true/false`。`loadSettings` 和保存回填已逐项复制非空值，允许 `false`，不用 `value || true`。主开关 `v-model="form.usage_show_cache_rate"`。子开关显示 `master && storedChild`，传 `:disabled="!form.usage_show_cache_rate"`，整行置灰，更新事件只在主开关开时写 `form.usage_show_cache_rate_to_users`。`frontend/src/components/common/Toggle.vue` 是单根原生 button，`disabled` 可透传；不改公用组件，不用 `watch` 清子值。重开恢复原偏好。
- `saveSettings` 手列的 `payload` 两个字段均提交原始布尔值，沿用 `settingsStepUp.run`、回读和 `await appStore.fetchPublicSettings(true)`、`await adminSettingsStore.fetch(true)`。只在保存成功后影响页面；别的会话下次刷新读新值，不承诺实时跨标签广播。当前 store 对在途公开请求会合并，测试确认正常保存后状态刷新，失败不乐观篡改全局开关。

| 总开关 | 子偏好 | 管理表格 / Excel | 用户表格 / CSV | 子开关显示 |
| --- | --- | --- | --- | --- |
| 缺配置 | 缺配置 | 显示 / 有列 | 隐藏 / 无列 | 关，可操作 |
| 关 | 关或开 | 隐藏 / 无列 | 隐藏 / 无列 | 关，禁用 |
| 开 | 关 | 显示 / 有列 | 隐藏 / 无列 | 关，可操作 |
| 开 | 开 | 显示 / 有列 | 显示 / 有列 | 开，可操作 |

### 3.3 单条纯函数、表格与导出

`backend/internal/handler/dto/types.go` 的 `UsageLog`、嵌入它的 `AdminUsageLog` 及 `backend/internal/handler/dto/mappers.go` 已有四字段；前端 `UsageLog` / `AdminUsageLog` 相同。**只读，不加每条日志的后端字段。**

单条比例固定为 `cache_read_tokens / (input_tokens + cache_read_tokens + cache_creation_tokens)`。`frontend/src/utils/cacheRate.ts` 用 `Pick<UsageLog, 'input_tokens' | 'cache_read_tokens' | 'cache_creation_tokens' | 'image_count'>`，不导入 store、Vue、i18n 或 API。

1. `getRequestCacheRate(row)` 返回 `{ input, read, creation, denominator, percent, reason }`。数值按 `?? 0` 归一，三个互斥字段分别为未缓存输入、缓存读取、缓存写入。`denominator = input + read + creation`。`image_count > 0` 优先，或分母 `<= 0` 时 `percent = null`，`reason` 为 `image` 或 `empty`。非有限值视为不可计算，不产生 `NaN%`。有效时 `percent = 100 * read / denominator`，`reason = null`。不再加输出、图片缓存、图片输入输出或 `cache_creation_5m/1h/30m/12h_tokens`，也不从原字段再次减去图片 Token。不要套用 `isImageUsage` 或 `formatUsageOutputRate` 更宽的排除条件。
2. `formatRequestCacheRate(row)` 复用上一步。无效返回 ASCII `-`；有分母且 `read === 0` 返回 `0%`；其余用 `tenths = Math.round(1000 * read / denominator)`，先乘后除，只舍入一次。正值且 `tenths <= 0` 返回字面量 `<0.1%`，`tenths >= 1000` 返回 `100%`，其它为 `(tenths / 10).toFixed(1) + '%'`。不要用 `percent < 0.1` 判极小值，正好 `0.05%` 应显示 `0.1%`。模板以文本插值输出，不能用 `v-html`。
3. 单条颜色按纯净稿：无值灰色，零和极小非零琥珀色，正常命中 emerald。竖条仍只表示首字和总耗时。账号聚合的颜色及格式不同，见第 6 节。
4. 两个 `UsageView.vue` 各建 `computed` 的 `showCacheRate`，读取 `appStore.cachedPublicSettings` 并传固定 `'admin'` / `'user'`，以 `:show-cache-rate="showCacheRate"` 传给 `UsageTable`。`Props.showCacheRate?: boolean` 默认 `false`；模板直接读 `props.showCacheRate`，不要在 setup 把它拷贝成非响应式常量。关闭时连第四行及浮层都不挂载。
5. `#cell-latency` 的两列 grid 内，在 `data-testid="output-tps"` 后用 `template v-if` 加标签、数值两个直接子节点（数值 `data-testid="usage-cache-rate"`）。沿用字号、`tabular-nums`、`items-stretch` 和原有 `w-1` 竖条，自然撑到第 4 行；不改首字缺省值、TPS、原渐变、列选择器、错误请求和排行页。原界面实际使用 `usage.latency` / `usage.outputTps`，不要重命名旧文案。
6. 数值支持 `mouseenter` / `mouseleave`、`focus` / `blur`、Escape，`tabindex="0"`。复用表内 `placeTooltip` 和 `frontend/src/utils/floatingPanel.ts` 的 `getTooltipPosition`。整张表只增加一个 `Teleport to="body"` 的懒挂载浮层，独立于费用和 Token 浮层，`role="tooltip"`，固定定位、边界限宽、`pointer-events-none`。显示未缓存输入、读取、写入三个完整整数（含零），以及 `98,400 / (1,280 + 98,400 + 2,100) = 96.7%`。无效行给原因，不输出 `0/0`；关开关、换数据或离开触发器时清浮层，异步测量先检查节点还在。
7. `admin/UsageView.vue:575` 的 `exportToExcel` 和 `user/UsageView.vue:663` 的 `exportToCSV` 均在**第一次 await 之前**保存 `const includeCacheRate = showCacheRate.value`，整次导出表头和每行用同一常量条件展开数组，关闭时展开 `[]`，不能出空列。Excel 在 `t('admin.usage.cacheCreationTokens')`（现中文为「缓存创建 Token」，即缓存写入）与 `t('admin.usage.inputCost')` 间加 `t('usage.cacheRate')`，每页 `log.cache_creation_tokens` 后插 `formatRequestCacheRate(log)` 字符串。保留 100 条一页、`sheet_add_aoa`、进度、取消和数值费用类型。
8. CSV 沿用既有固定英文协议，在 `Cache Creation Tokens` 与 `Rate Multiplier` 之间插入 `Cache Rate`，行值同 Excel，先插列再整体 `.map(escapeCSVValue)`。不要改 BOM、ASCII `-` 特判、防公式注入、原过滤和排序快照、每页 1000、429 `Retry-After`、文件名和用户字段裁剪。隐藏耗时列只是个人列偏好，不额外影响导出。

## 4. B：数据契约与调用边界

### 4.1 结构与 JSON

新增类型放在 `backend/internal/pkg/usagestats/account_stats.go`，与 `frontend/src/types/index.ts` 对照。比例在接口上是**百分数 0 到 100**，不是 0 到 1，不在 SQL/Go 中预先取一位小数。

| Go 类型与字段 | JSON / TS | 语义 |
| --- | --- | --- |
| `CacheRateStats.N int64` | `n: number` | 有效请求数，含真实零命中 |
| `CacheRateStats.AvgPct *float64` | `avg_pct: number \| null` | 主口径，单请求等权平均 |
| `CacheRateStats.WeightedPct *float64` | `weighted_pct: number \| null` | 辅助口径，Token 加权总缓存率 |
| `CacheRateStats.CacheReadTokens int64` | `cache_read_tokens: number` | 同一有效样本集合的读取量 |
| `CacheRateStats.CacheCreationTokens int64` | `cache_creation_tokens: number` | 同集合的写入量 |
| `CacheRateStats.InputTokens int64` | `input_tokens: number` | 同集合的未缓存输入量 |
| `AccountCacheRate.Last60m CacheRateStats` | `last_60m: CacheRateStats` | 滚动 60 分钟 |
| `AccountCacheRate.Today CacheRateStats` | `today: CacheRateStats` | 业务时区当天累计 |
| `AccountCacheRate.Period *CacheRateStats` | `period?: CacheRateStats` | 仅弹窗报告期，`json:"period,omitempty"` |

`usagestats.AccountStats`、`service.WindowStats` 和 `usagestats.AccountUsageSummary` 各加 `CacheRate *usagestats.AccountCacheRate`（同包不带限定名），标签 `json:"cache_rate,omitempty"`。`WindowStats`、`AccountUsageSummary` 的 TS 字段为 `cache_rate?: AccountCacheRate | null`。`AccountUsageStatsResponse.summary` 已使用此类型，无新增外层 DTO。保留 `AccountUsageHistory`、`UsageStats`、`summary.today` 原结构。不要把窗口挂在可空的 `summary.today` 内：今天无请求但昨天最后一小时有请求时也要能显示。

批量 `POST /api/v1/admin/accounts/today-stats/batch` 的 `data` 示例（省略可选 `upstream_errors`）。`GET /api/v1/admin/accounts/:id/today-stats` 的 `data` 即一个账号的值，不包 `stats`：

```json
{
  "stats": {
    "42": {
      "requests": 1,
      "tokens": 99,
      "cost": 0.2,
      "standard_cost": 0.2,
      "user_cost": 0.3,
      "cache_rate": {
        "last_60m": {"n": 2, "avg_pct": 50, "weighted_pct": 1, "cache_read_tokens": 1, "cache_creation_tokens": 0, "input_tokens": 99},
        "today": {"n": 1, "avg_pct": 0, "weighted_pct": 0, "cache_read_tokens": 0, "cache_creation_tokens": 0, "input_tokens": 99}
      }
    }
  }
}
```

`GET /api/v1/admin/accounts/:id/stats?days=30` 在 `data.summary.cache_rate` 返回同一对窗口，另有 `period`，例如 `{"n":3,"avg_pct":50,"weighted_pct":25.5,"cache_read_tokens":51,"cache_creation_tokens":20,"input_tokens":129}`。`period.cache_read_tokens` 直接供「30天缓存读取」使用，不新增重复总数字段。`days` 参数维持缺省 30、合法 1 至 90；`period` 跟随请求范围，弹窗仍固定传 30。

**无样本与无字段不同**：正常完成统计时，即使账号在 SQL 中没有分组行，也要返回完整两个窗口；每个空窗口为 `{"n":0,"avg_pct":null,"weighted_pct":null,"cache_read_tokens":0,"cache_creation_tokens":0,"input_tokens":0}`，弹窗的空 `period` 同样存在。内部这六个字段不设 `omitempty`。仅旧接口、非今日配额窗口或失败降级允许缺 `cache_rate`；不能把缺字段合成 `n=0`，不能把 `null` 解析成 0。旧客户端忽略新增字段；新客户端遇旧响应不展示新增块，原功能照常。

### 4.2 账号列表、单账号与缓存

1. `backend/internal/server/routes/admin.go` 已有三个统计路由，不新增。普通管理请求 `AccountHandler.GetBatchTodayStats` 复用 `normalizeInt64IDList`（正数、去重、升序）；空列表直接 `{"stats":{}}`。捕获一次 `asOf := timezone.Now()`，从它推导 `todayStart := timezone.StartOfDay(asOf)`、`last60mStart := asOf.Add(-60*time.Minute)`，不使用浏览器日界、数据库 `CURRENT_DATE` 或 `Truncate(24*time.Hour)`。
2. `backend/internal/handler/admin/account_today_stats_cache.go` 保留 `newSnapshotCache(30 * time.Second)` 与原 `buildAccountTodayStatsBatchCacheKey`，例如 `accounts_today_stats:1,2`。将原 `gin.H` 快照负载换成包内类型 `accountTodayStatsSnapshot`，导出 `Stats map[int64]*service.WindowStats` 标签 `json:"stats"`，另存未导出 `dayStart time.Time`。`Get` 成功还要断言负载类型且 `dayStart.Equal(todayStart)`，两者均满足才能走现有 ETag / `If-None-Match` / 304。否则按 miss 执行，并用同一 `asOf` 生成的快照覆盖。保留 `Vary`、`ETag`、`X-Snapshot-Cache: hit|miss` 行为；日期元数据不进入 JSON 或 ETag。
3. 这样逻辑键为「业务日 + 规范化 ID 集合」，物理键仅 ID，不把滚动分钟或时间戳拼入键。`backend/internal/handler/admin/snapshot_cache.go` 是读到同一键才清过期项的 map，按分钟造键会长期积累。写入前要求 `timezone.Today().Equal(todayStart)`，且每个请求 ID 都有非 nil 的 `stats[id]` 和 `stats[id].CacheRate`（`n=0` 合格）。跨日才结束的旧请求或降级结果直接返回、不 `Set`。保留现有 `Get/Set`，它并不合并并发冷 miss；不声称全局只发一次 SQL，也不新增锁、重试、共享用户上下文或第二层缓存。TTL 内滚动统计是最近一次快照，跨日第一请求必须重算。
4. `AccountUsageService.GetTodayStatsBatch` 保留现有签名，委托新 `GetTodayStatsBatchAt(ctx, ids, asOf)`；普通 Handler 已取时钟，直接调用后者。把原权限校验、受限请求最多 100 个账号、逐 ID 授权、去重和空集早返都放在共同入口内。`backend/internal/handler/admin/custom_admin_key_statistics.go` 的 `scopedAdminStatistics` 先鉴权、绕开全权缓存和 ETag，继续调原包装方法；不要给仅有 `accounts.usage.read` 的调用方附加统计。
5. 在 `account_usage_service.go` 现有 `accountWindowStatsBatchReader` 旁加窄接口 `accountTodayStatsBatchReader`，方法 `GetAccountTodayStatsBatch(ctx context.Context, accountIDs []int64, asOf time.Time) (map[int64]*usagestats.AccountStats, error)`。`backend/internal/repository/usage_log_repo.go` 的 `NewUsageLogRepository` 实际返回 `*usageLogRepository`，在这个具体类型实现新方法即可，无须扩张大接口的批量要求。优先按此接口发第 5.1 节 SQL，**替代**该次旧批量调用；用 `windowStatsFromAccountStats` 复制原五值和 `CacheRate`，不要逐行再补查询。
6. `GetTodayStats` 单账号保留授权和错误语义，实际仓库用同一新方法传一个 ID，走同一映射，不能另查一次原今日统计。没有窄接口的老实现仍用原 `GetAccountTodayStats`。不改原仓库 `GetAccountTodayStats`，Grok 本地用量也会调用它。`attachTodayUpstreamErrors` 接收同一 `todayStart`，保留启用监控时一次已有 `ops_error_logs` 查询及失败时忽略错误次数的语义。它既不是缓存率样本来源，也不是新增的 `usage_logs` 扫描。
7. 兼容和故障：仅仓库不支持新接口时才尝试旧 `GetAccountWindowStatsBatch`。新批量 SQL 返回错误先检查 `ctx.Err()`，取消直接返回；其它错误记录一条带账号数量和原因的日志，直接进入原 `errgroup.SetLimit(8)` 单账号降级，不串行再试旧批量；旧实现的原有降级也保留。降级只保留原五项和可用的上游错误数，`cache_rate` 缺省，禁止为缓存率再发任何补查。区分「批量成功但无行」与「读取失败」，后者不伪造有效空窗口。正常生产路径无逐账号查询；异常降级的已有开销应单独监测。
8. `addWindowStats` 的 `windowStatsCacheTTL = 1 * time.Minute` 仅用于 5h/7d 配额，键含 `accountID` 和 `duration` 且校验 `startTime`。不改 `backend/internal/service/gateway_scheduling.go`、`backend/internal/service/grok_free_quota_gate.go`、`GetAccountWindowStats[Batch]` 的 SQL、缓存或签名。不要把两套缓存率附加到 `UsageProgress.window_stats`。

### 4.3 弹窗时钟

`AccountHandler.GetStats` 已用 `now := timezone.Now()` 和 `AddDate` 构造 `[startTime, endTime)`，起点是 `now` 往前 `days-1` 个自然日零点，终点是明日零点。保留原区间，把同一个 `now` 作为最后一个 `asOf time.Time` 参数显式传给 `AccountUsageService.GetAccountUsageStats` → `UsageLogRepository.GetAccountUsageStats` → `usageLogRepository.GetAccountUsageStats`。此处只改内部 Go 调用，不改 HTTP 合约；第 8 节列明所有直接实现/调用，包括测试替身。不要把时间藏进全局变量或 `context`。

- 仓库与 Service 的 `todayStr` 都从 `asOf.In(timezone.Location())` 得到，避免慢查询期间跨日、错误次数和缓存率落在不同天。用于测试的 `asOf` 也位于报告期内，`startTime <= asOf <= endTime`。滚动窗口按绝对 60 分钟计算，业务日按配置时区自然日计算。
- 不改 `history`、`summary.today`、活跃天数、峰值、`mergeAccountDailyUpstreamErrors`、按模型/入站/上游端点的查询和降级。原 `daysCount = int(endTime.Sub(startTime).Hours()/24) + 1` 在整 30 天时可能为 31；**不拿它推算窗口或拼新增标题**，也不顺便修改已有显示。用 Handler 的实际边界，新增标题跟固定 30 天的请求。

## 5. SQL 与扫描契约

`backend/migrations/001_init.sql` 中三项 Token 为 `INT NOT NULL DEFAULT 0`，`created_at` 为 `TIMESTAMPTZ`；`backend/migrations/029_usage_log_image_fields.sql` 中 `image_count` 的历史定义允许 NULL。参照 `backend/migrations/010_add_usage_logs_aggregated_indexes.sql` 的 `(account_id, created_at)`，保持范围条件作用于裸列。上述文件与 `backend/ent/schema/usage_log.go` 都只读。

所有窗口主口径是逐行 `100.0 * rd / NULLIF(den, 0)` 后再 `AVG`，不是 `SUM(rd)/SUM(den)`；加权值才用后者。三项先各自空值归零，**第一次加法前**转 `numeric`，避免先用 int4 相加溢出。只按 `COALESCE(image_count, 0) = 0 AND den > 0` 过滤新指标；不在总 `WHERE` 中删图像、无文本或零命中行。计数和三项汇总使用与比例完全相同的谓词。SQL 不 `ROUND`，只在最后一步将比例转 `double precision`。每条 SQL 只引用一次 `usage_logs`，下列 CTE 各只被引用一次，不做自连接或每账号相关子查询。

### 5.1 今日批量查询

参数顺序固定：`$1 = pq.Array(accountIDs)`，`$2 = todayStart`，`$3 = last60mStart`，`$4 = asOf`。在 `GetAccountTodayStatsBatch` 入口空集直接返回，按 `asOf` 计算边界再调用 `r.sql.QueryContext`。旧五项保持原 `created_at >= todayStart` 及原计费口径；新增两组严格取左闭右开快照 `[窗口起点, asOf)`。下限扩大后要给**旧五项全部**单独加 `FILTER`，避免 00:00 至 00:59 的昨日费用串入今日。

```sql
WITH base AS (
    SELECT account_id, created_at,
           COALESCE(input_tokens, 0) AS inp,
           COALESCE(cache_read_tokens, 0) AS rd,
           COALESCE(cache_creation_tokens, 0) AS wr,
           COALESCE(output_tokens, 0) AS out_tok,
           COALESCE(image_count, 0) = 0 AS no_image,
           COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1) AS account_cost,
           total_cost, actual_cost
    FROM usage_logs
    WHERE account_id = ANY($1::bigint[])
      AND created_at >= LEAST($2::timestamptz, $3::timestamptz)
), measured AS (
    SELECT base.*, inp::numeric + rd + wr AS den
    FROM base
), marked AS (
    SELECT measured.*,
           created_at >= $2 AS in_day,
           no_image AND den > 0 AND created_at >= $3 AND created_at < $4::timestamptz AS ok_60m,
           no_image AND den > 0 AND created_at >= $2 AND created_at < $4::timestamptz AS ok_today
    FROM measured
)
SELECT account_id,
       COUNT(*) FILTER (WHERE in_day) AS requests,
       COALESCE(SUM(inp::bigint + out_tok + wr + rd) FILTER (WHERE in_day), 0)::bigint AS tokens,
       COALESCE(SUM(account_cost) FILTER (WHERE in_day), 0) AS cost,
       COALESCE(SUM(total_cost) FILTER (WHERE in_day), 0) AS standard_cost,
       COALESCE(SUM(actual_cost) FILTER (WHERE in_day), 0) AS user_cost,
       COUNT(*) FILTER (WHERE ok_60m) AS n_60m,
       (AVG(100.0 * rd / NULLIF(den, 0)) FILTER (WHERE ok_60m))::double precision AS avg_60m,
       (100.0 * (SUM(rd) FILTER (WHERE ok_60m)) /
           NULLIF(SUM(den) FILTER (WHERE ok_60m), 0))::double precision AS weighted_60m,
       COALESCE(SUM(rd) FILTER (WHERE ok_60m), 0) AS read_60m,
       COALESCE(SUM(wr) FILTER (WHERE ok_60m), 0) AS write_60m,
       COALESCE(SUM(inp) FILTER (WHERE ok_60m), 0) AS input_60m,
       COUNT(*) FILTER (WHERE ok_today) AS n_today,
       (AVG(100.0 * rd / NULLIF(den, 0)) FILTER (WHERE ok_today))::double precision AS avg_today,
       (100.0 * (SUM(rd) FILTER (WHERE ok_today)) /
           NULLIF(SUM(den) FILTER (WHERE ok_today), 0))::double precision AS weighted_today,
       COALESCE(SUM(rd) FILTER (WHERE ok_today), 0) AS read_today,
       COALESCE(SUM(wr) FILTER (WHERE ok_today), 0) AS write_today,
       COALESCE(SUM(inp) FILTER (WHERE ok_today), 0) AS input_today
FROM marked
GROUP BY account_id
```

扫描顺序共 18 列：账号 ID、原五项、近 60m 六项、今日六项。每行创建独立 `AccountStats` 和 `AccountCacheRate`。每组六项按 `N, AvgPct, WeightedPct, CacheReadTokens, CacheCreationTokens, InputTokens` 取地址；`database/sql` 扫入可空比例字段的地址（`**float64`），非 NULL 的 0 必须保留非 nil 指针。`rows.Scan`、`rows.Err()` 和关闭错误沿用仓库处理；对请求中未出行的 ID 补 `AccountStats{CacheRate: &usagestats.AccountCacheRate{}}`，不可复用一个可变指针。只出现在昨日滚动段的账号要保留其 `last_60m`，不能按今日 `requests == 0` 再清空。

### 5.2 弹窗原平均响应查询的替换

`usage_log_repo_stats.go:1069` 原本已有 `scanSingleRow` 查 `COALESCE(AVG(duration_ms), 0)`，**替换它**，不追加查询。`$1 = accountID`，`$2/$3/$4` 同前，`$5 = startTime`，`$6 = endTime`。`days=1` 且刚过午夜时，下限必须允许上一日的滚动段；旧平均耗时仍只用原报告范围、忽略 NULL、不排除生图。`period` 取 `[startTime, endTime)` 内截至 `asOf` 的有效文本请求。相同的 12 个窗口投影建议提为一个包内静态 SQL 常量供两处拼接；下面展开以固定顺序，不引入动态字段名或外部输入拼接。

```sql
WITH base AS (
    SELECT created_at, duration_ms,
           COALESCE(input_tokens, 0) AS inp,
           COALESCE(cache_read_tokens, 0) AS rd,
           COALESCE(cache_creation_tokens, 0) AS wr,
           COALESCE(image_count, 0) = 0 AS no_image
    FROM usage_logs
    WHERE account_id = $1
      AND created_at >= LEAST($2::timestamptz, $3::timestamptz, $5::timestamptz)
      AND created_at < $6::timestamptz
), measured AS (
    SELECT base.*, inp::numeric + rd + wr AS den
    FROM base
), marked AS (
    SELECT measured.*,
           created_at >= $5 AS in_period,
           no_image AND den > 0 AND created_at >= $3 AND created_at < $4::timestamptz AS ok_60m,
           no_image AND den > 0 AND created_at >= $2 AND created_at < $4::timestamptz AS ok_today,
           no_image AND den > 0 AND created_at >= $5 AND created_at < $4::timestamptz AS ok_period
    FROM measured
)
SELECT COALESCE(AVG(duration_ms) FILTER (WHERE in_period), 0) AS avg_duration_ms,
       COUNT(*) FILTER (WHERE ok_60m) AS n_60m,
       (AVG(100.0 * rd / NULLIF(den, 0)) FILTER (WHERE ok_60m))::double precision AS avg_60m,
       (100.0 * (SUM(rd) FILTER (WHERE ok_60m)) /
           NULLIF(SUM(den) FILTER (WHERE ok_60m), 0))::double precision AS weighted_60m,
       COALESCE(SUM(rd) FILTER (WHERE ok_60m), 0) AS read_60m,
       COALESCE(SUM(wr) FILTER (WHERE ok_60m), 0) AS write_60m,
       COALESCE(SUM(inp) FILTER (WHERE ok_60m), 0) AS input_60m,
       COUNT(*) FILTER (WHERE ok_today) AS n_today,
       (AVG(100.0 * rd / NULLIF(den, 0)) FILTER (WHERE ok_today))::double precision AS avg_today,
       (100.0 * (SUM(rd) FILTER (WHERE ok_today)) /
           NULLIF(SUM(den) FILTER (WHERE ok_today), 0))::double precision AS weighted_today,
       COALESCE(SUM(rd) FILTER (WHERE ok_today), 0) AS read_today,
       COALESCE(SUM(wr) FILTER (WHERE ok_today), 0) AS write_today,
       COALESCE(SUM(inp) FILTER (WHERE ok_today), 0) AS input_today,
       COUNT(*) FILTER (WHERE ok_period) AS n_period,
       (AVG(100.0 * rd / NULLIF(den, 0)) FILTER (WHERE ok_period))::double precision AS avg_period,
       (100.0 * (SUM(rd) FILTER (WHERE ok_period)) /
           NULLIF(SUM(den) FILTER (WHERE ok_period), 0))::double precision AS weighted_period,
       COALESCE(SUM(rd) FILTER (WHERE ok_period), 0) AS read_period,
       COALESCE(SUM(wr) FILTER (WHERE ok_period), 0) AS write_period,
       COALESCE(SUM(inp) FILTER (WHERE ok_period), 0) AS input_period
FROM marked
```

扫描 19 列：原 `avgDuration`、近 60m、今日、报告期。预分配 `Period: &usagestats.CacheRateStats{}`，复用同一个六列目标顺序。`summary.CacheRate` 在创建 `AccountUsageSummary` 时赋值，不依赖 `history` 长度。全空仍有一行。`AVG(duration_ms)` 不要改成 `AVG(COALESCE(duration_ms, 0))`。已有按日、模型、两种端点等查询仍存在；「零额外扫表」指列表每次正常批量只一条 `usage_logs` SQL、弹窗不比原来多一条，并非承诺整个弹窗只有一条 SQL。

## 6. B：前端渲染与交互

### 6.1 只用父级今日统计

`frontend/src/api/admin/accounts.ts` 的 `BatchTodayStatsResponse.stats: Record<string, WindowStats>`、`getBatchTodayStats`、`getTodayStats`、`getStats` 已引用共享类型，接口文件无需改动。页面拿的是拆包后的 `result.stats`，不是 `result.data.stats`。

1. `AccountsView.vue:942` 的 `refreshTodayStatsBatch` 已映射 `accounts.value.map(account => account.id)`，不要按 `accountSupportsBatchUsage`、平台、配额资格或桌面/移动端过滤。保持 `hiddenColumns.has('today_stats') && hiddenColumns.has('usage')` 才跳过；任一列可见都要加载。`DEFAULT_HIDDEN_COLUMNS`、`allColumns`、简单模式、列顺序、`header-usage` 的原 `usageWindowsHint` 均不变。
2. 保留 `load/reload`、翻页/筛选后 `pendingTodayStatsRefresh`、列重新显示、手动刷新和自动 `listWithEtag` 即使 304 后的原统计刷新。不要增加 `watch(accounts)` 全量拉取、定时器、每行请求或 Tooltip 请求。`todayStatsReqSeq` 防乱序，空页清空；在双隐藏早返前也使已发请求序号失效。按 `String(row.id)` 取值，整份 `serverStats[key]` 赋给 `nextStats`，不手拣旧五字段。`buildDefaultTodayStats()` 不捏造 `cache_rate`。
3. 唯一要补的换页入口是 `applyUpstreamBillingRateSnapshots`：当前排序校正时 `await load({ refreshTodayStats: false })`。保留轻量刷新不拉统计；仅当这次重载后的实际 ID 集合出现之前页面没有的账号时，在该分支调用一次已有 `refreshTodayStatsBatch()`，不要对同一组 ID 的重排、倍率变化或普通轮询再拉。重载前后以 ID 集合比较，不以行位置分配统计。
4. `#cell-usage` 继续传 `:today-stats="todayStatsByAccountId[String(row.id)] ?? null"`、`:today-stats-loading="todayStatsLoading"`，增加 `:today-stats-error="!!todayStatsError"`（子组件可选布尔、默认 false），不要把配额 `batchedUsageError` 当成统计错误。`#cell-today_stats` 原样；`frontend/src/components/account/AccountTodayStatsCell.vue` 只读取旧字段，已处理费用、错误次数、骨架和无数据，不重复加缓存率。测试传入扩展对象仍显示原内容即可。
5. 桌面 `queueBatchedUsage` → `/usage/batch` 和移动端 `IntersectionObserver` → 单个 `/usage` 管的是配额；父 `USAGE_BATCH_CACHE_TTL`、子 `USAGE_CACHE_TTL` 都是 5 分钟。不要把缓存率写入二者、不要因统计更新触发 `manualRefreshToken` 或 `usageRefreshKey`。已有 `getById` 打开完整账号详情也不是统计请求。

### 6.2 `AccountUsageCell.vue` 全分支覆盖

基线第一根 `div ref="rootRef" v-if="showUsageWindows"` 在第 2 行，第二根 `div ref="rootRef" v-else` 在第 697 行。保留一个真实的 `div ref="rootRef"`，内层两个原根改为成对 `template v-if="showUsageWindows"` / `template v-else`，原内部分支、顺序、事件和内容不动。原 `:aria-busy="loading || activeQueryLoading"` 在外根按原第一分支条件保留。**在第二个 template 的闭合之后、同一根 div 结束前**挂一个 `AccountCacheRateRows`，不在每个分支各复制一份。保持单一、稳定、可观测的 `rootRef`，不把 ref 放到 template 或多根组件上。

| 原分支 | 必须保留，且缓存率位于这些内容之后 |
| --- | --- |
| Anthropic OAuth / Setup-Token | 不同骨架行、错误、5h/7d、Sonnet/Fable、主动查询、重置和被动来源 |
| OpenAI OAuth | 已有快照、未知配额、失败警示、更新时间、重置按钮、加载/空态 |
| Antigravity OAuth | 原本地 A/U 费用、等级、禁用/验证/重授权、分组条、旧配额、AI Credits、刷新 |
| Grok OAuth | 免费 24h 与付费 7d/30d、预付费、未知/失败/重试；不重新插入已删的本地胶囊 |
| `isMultiProtocolApiKeyPlatform` | Ollama Cloud 与 OpenCode Go 资格优先且互斥；其它 CN、Command Code、Cline 的配额、余额、无端点占位 |
| Gemini 非第三方 | OAuth、官方 Key 模拟额度、Vertex `service_account` 的今日徽章与配额、无限额状态 |
| 第一根末尾 `v-else` | 其它 OAuth/Setup-Token 的 `-` 仍在；有统计时其下仍有两行 |
| 第二根 | 保留 `AccountQuotaInfo` 防御分支；普通 API Key / Bedrock / Gemini 第三方 Key / `ollama_cloud` 本体及挂载的 OpenCode Go 继续显示原嵌入单元格、今日徽章、骨架、1d/7d/total 条与兜底 `-` |

只看 `todayStats?.cache_rate` 判断是否有统计对象，不依赖 `usageInfo`、`showGeminiTodayStats`、`shouldFetchUsage`、`todayStats.requests`、上游状态或 `n` 的真假。状态优先级如下：

- 有统计对象：显示两行；刷新期间保留上次快照。刷新失败且已有值，保留旧值并在浮层提示「刷新失败，显示上次结果」，不把旧值说成零命中。
- 首次加载且无对象：保留原配额和所有原骨架，新增区用紧凑两行骨架，不显示 `0%` 或「未采集」。统计失败且无快照：新增区只给本地化「缓存率加载失败」，不输出原始异常。
- 已成功但无该字段（旧后端、缺 ID 或降级）：不挂新增块、不破坏原占位。`todayStats:null`、无配额、非加载、非错误的老断言 `wrapper.text().trim() === '-'` 应原样通过。
- 有对象但某窗口 `n === 0`：该行显示「未采集」，只隐藏该行的 `n=`，保留空的第三个网格位，另一行照常。不要隐藏整块或把 0 当作无数据。

### 6.3 账号纯函数、两行和 Tooltip

`cacheRate.ts` 另导出 `formatAccountCacheRate(stats, metric: 'avg_pct' | 'weighted_pct')` 与 `accountCacheRateTone(stats)`。前者在缺统计、`n <= 0`、比率为 null/非有限值时返回 `null`，由组件翻译；有效 `0` 显示 `0.0%`，`100` 显示 `100.0%`，其余四舍五入 1 位并限制到 100，正数舍入为零沿用 `<0.1%`。后端已乘 100，不再乘 100，不根据三项汇总重算主口径。显示 `n` 用完整分组整数，不用 `1.0K`；只在卡片的 Token 总量用原 `formatTokens`。

演示稿给出 `41.5%` 红、`78.6%` 和 `88.4%` 绿、无值灰，未规定数值分界。本方案把**展示档位**定为按未舍入主口径 `< 50` 红、`50 ≤ 值 < 75` 琥珀、`≥ 75` emerald，无样本灰，作为可单测的前端常量，不是报警策略。类名用完整的 `text-red-600 dark:text-red-400`、`text-amber-600 dark:text-amber-400`、`text-emerald-600 dark:text-emerald-400`、`text-gray-400 dark:text-gray-500`。不要动态拼 Tailwind 类，不读取渠道监控阈值，不按加权值或两个窗口间差值改色。

新增展示组件 `AccountCacheRateRows.vue`，只收 `cacheRate: AccountCacheRate`、`variant: 'list' | 'overview' | 'period'`、`stale?: boolean`；无 API、无 store。`list` / `overview` 依次取 `last_60m`、`today`，`period` 只取 `period`。双方共用展示函数和同一套浮层。

```text
近60m   41.5%      n=28
今日    78.6%     n=215
```

- `list` 在已有用量下方使用细顶边线、约 5px 顶距、4px 上内边距，透明底。一个 3 列、2 行的 grid，列宽 `max-content max-content minmax(max-content, 1fr)`，约 6px 列距、2px 行距。标签左对齐，百分比 `font-semibold tabular-nums` 同起点，样本数小一号灰色 `justify-self-end`。每窗口固定三个网格位，可用 `template v-for` 平铺 6 个子节点。窗口绝不左右并排，不把整行变成单一长字符串，不加表头、标签胶囊或水平图。英文允许标签列按内容扩展；手机保留上下两行。
- 悬停整个双行区或键盘聚焦时，一个浮层按顺序展示两个窗口，主值、Token 加权总缓存率、有效 `n`、`读 / 写 / 未缓存` 三项**完整**汇总，示例 `1 / 0 / 99`；无样本给原因，不报告「疑似断缓存」等推断。弹窗 `period` 浮层仅展示报告期同一组明细。聚合区内数值为文本，标签和数值不要混入 HTML 字符串。
- 采用 `Teleport to="body"` + `v-if`，仅打开时渲染一份 `role="tooltip"`，`fixed z-[99999] pointer-events-none`，参照 `UsageTable` 的 `nextTick` 测量和 `getTooltipPosition`；限宽 `min(22rem, calc(100vw - 16px))`，明细允许换行，避免 `DataTable` / `BaseDialog` 裁剪。触发容器 `tabindex="0"`、焦点可见，悬停或聚焦打开，离开且无焦点、失焦且无悬停、Escape、滚动、缩放或卸载关闭；用唯一 ID 关联 `aria-describedby`。仅在打开时绑定临时视口监听，关闭/卸载移除，不给每个单元格常驻全局监听。`frontend/src/components/common/HelpTooltip.vue` 当前挂载时每实例绑定四个全局监听，故继续用于已有表头，不给每行的两个窗口各装一个。

### 6.4 弹窗卡片位置

`AccountStatsModal.vue` 仍只用 `adminAPI.accounts.getStats(account.id, 30)`，与列表是否隐藏、是否已取得 batch 无关。保留顶部账号条、加载/无数据/关闭、Row 1 四张渐变卡、Row 2 三张卡、Row 3 三张卡，以及趋势、模型、入站端点、上游端点图和原上游错误序列。

| 位置 | 追加内容 |
| --- | --- |
| Row 2「今日概览」原 Token 和可选 `today-upstream-errors` 之后，不能放入其 `v-if` | 有 `summary.cache_rate` 就渲染 `variant="overview"`，两行「近60m平均缓存」「今日平均缓存」，右侧主值和轻量 `n=xx`；`summary.today === null` 也能看跨日滚动值。 |
| Row 3「累计 Token」日均 Token 后 | 有 `period` 就加「30天缓存读取」，有样本用原 `formatTokens(period.cache_read_tokens)`，真实零为 `0`，空样本为「未采集」。 |
| Row 3「性能」活跃天数和可选 `total-upstream-errors` 之后，独立于错误开关 | 有 `period` 就加 `variant="period"` 行「30天平均缓存」，如 `82.4% (加权91.1%)`，浮层含 `n` 和双口径、三项总数。无样本不加括号、不显示样本后缀。 |

基线只 `watch(() => props.show)`。将加载触发合并为一个对 `show` 和 `account?.id` 的监听；打开且有 ID 时只发一次，关闭、ID 变化使旧请求序号失效。只允许最新序号更新 `stats/loading`（包括 catch/finally），防止快速从账号 A 切到 B 后 A 的缓存率覆盖 B。保留打开前原 `AccountsView` 的账号详情加载和现有错误处理，不另外拉 `today-stats`。

## 7. 新增 i18n 键值全集

路径按第 2 节中英文文件成对添加。`usage.*` 在 `dashboard.ts` 的 `usage`，不是 `admin/resources.ts`；`admin.accounts.*` 在 `admin/accounts.ts` 的 `accounts` 下；`admin.settings.*` 在 `admin/settings.ts` 的 `settings` 下。插值参数两种语言完全相同，模板调用静态全键。不要改已有 `usage.cacheHitRate`、`usage.outputTpsHint`、`admin.accounts.usageWindowsHint`、报错次数、渠道监控或注册文案。

| 完整键 | 简体中文 | English |
| --- | --- | --- |
| `usage.cacheRate` | 缓存率 | Cache Rate |
| `usage.cacheRateTokens` | 未缓存输入：{input}；缓存读取：{read}；缓存写入：{creation} | Uncached input: {input}; cache read: {read}; cache creation: {creation} |
| `usage.cacheRateFormula` | {read} / ({input} + {read} + {creation}) = {rate} | {read} / ({input} + {read} + {creation}) = {rate} |
| `usage.cacheRateImageExcluded` | 生图请求不计入缓存率。 | Image generation requests are excluded from the cache rate. |
| `usage.cacheRateNoInput` | 无有效文本输入，无法计算缓存率。 | No valid text input to calculate a cache rate. |
| `admin.settings.features.usageCacheRate.title` | 使用记录缓存率展示 | Cache Rate in Usage Records |
| `admin.settings.features.usageCacheRate.enabled` | 显示单条请求缓存率 | Show the cache rate for each request |
| `admin.settings.features.usageCacheRate.enabledHint` | 总开关（默认开启）。开启后在使用记录耗时列第 4 行及导出文件中输出单条缓存率。 | On by default. Shows the per-request cache rate on the fourth line of the latency column and in exports. |
| `admin.settings.features.usageCacheRate.toUsers` | 向普通用户展示缓存率 | Show cache rates to users |
| `admin.settings.features.usageCacheRate.toUsersHint` | 默认关闭（仅管理员可见）。开启后终端用户在个人使用记录与 CSV 导出中也可看到单条缓存率。 | Off by default (admins only). When enabled, users can also see the per-request cache rate in their usage records and CSV exports. |
| `admin.accounts.cacheRate.last60m` | 近60m | Last 60m |
| `admin.accounts.cacheRate.today` | 今日 | Today |
| `admin.accounts.cacheRate.last60mWindow` | 近 60 分钟窗口 | Last 60 Minutes |
| `admin.accounts.cacheRate.todayWindow` | 今日累计窗口 | Today So Far |
| `admin.accounts.cacheRate.periodWindow` | 近30天 | Last 30 Days |
| `admin.accounts.cacheRate.average` | 单请求平均（主） | Per-request average (primary) |
| `admin.accounts.cacheRate.weighted` | Token 加权总缓存率 | Token-weighted cache rate |
| `admin.accounts.cacheRate.tokenTotals` | 读 / 写 / 未缓存 | Read / Created / Uncached |
| `admin.accounts.cacheRate.samples` | 有效样本 n={count} | Valid samples: n={count} |
| `admin.accounts.cacheRate.notCollected` | 未采集 | Not collected |
| `admin.accounts.cacheRate.noSamples` | 此窗口暂无有效文本请求，已排除生图请求。 | No valid text requests in this window. Image generation is excluded. |
| `admin.accounts.cacheRate.loadFailed` | 缓存率加载失败 | Could not load cache rates |
| `admin.accounts.cacheRate.stale` | 刷新失败，显示上次结果 | Refresh failed. Showing the previous result. |
| `admin.accounts.stats.last60mAvgCache` | 近60m平均缓存 | Avg. Cache Rate (60m) |
| `admin.accounts.stats.todayAvgCache` | 今日平均缓存 | Avg. Cache Rate Today |
| `admin.accounts.stats.periodCacheRead` | 30天缓存读取 | 30-Day Cache Read Tokens |
| `admin.accounts.stats.periodAvgCache` | 30天平均缓存 | 30-Day Avg. Cache Rate |
| `admin.accounts.stats.weightedCacheHint` | (加权{rate}) | (weighted {rate}) |

紧凑样本记号 `n=…`、`-`、`<0.1%`、`%`、数字、公式运算符是不随语言变化的记号。`<0.1%` 来自格式化函数，不作为 HTML 消息写进 locale。CSV 的固定英文 `Cache Rate` 是文件格式常量，Excel 表头和所有界面复用上述语言键。

## 8. 分步 TDD 实施计划

阶段 2 每步先写测试，运行相应子集确认因目标缺失失败，再写最少实现并重跑；接口变动先让所有显式替身能编译，再验证业务断言。不要用跳过、删断言、放宽快照或修改无关文案来消红。阶段 3 独立跑回归、构建与人工验收。以下均是待执行的任务，不是阶段 1 的测试通过记录。

### 步骤 1：设置持久化、契约和注入

- [ ] `backend/internal/service/setting_service_update_test.go`：复用已有初始化、`settingUpdateRepoStub` 和 `settingGetAllRepoStub`，断言新装写 `"true"/"false"`、存量缺键、显式关/开、非法子值、持久化 map 两项齐全及读回一致。
- [ ] `backend/internal/service/setting_service_public_test.go`：参照 `TestSettingService_GetPublicSettingsForInjection_MirrorsSubscriptionEnabled`，用按请求键过滤的 `settingPublicRepoStub` 验证 `GetMultiple` 实际包含两键；公开结构、注入 JSON 的四种组合和缺省完全一致。
- [ ] `backend/internal/handler/setting_handler_public_test.go`：验证真实 `data` 中两字段都存在且是布尔，尤其 `false` 不得消失。保留 `backend/internal/handler/dto/public_settings_injection_schema_test.go` 的 `TestPublicSettingsInjectionPayload_SchemaDoesNotDrift` 原样。
- [ ] `backend/internal/handler/admin/setting_handler_partial_payload_test.go`：复用 `newStepUpSwitchTestHandler`、`doUpdateSettings`。依次 PUT 子开、主关、无关字段、主开、显式子关；检查存储、响应和 `diffSettings`，仅变化键入审计。`nil` 不覆盖，`false` 可写；验证总关不清子偏好。
- [ ] `backend/internal/server/api_contract_test.go`：`TestAPIContracts` 两份完整管理 GET 预期 JSON（`GET /api/v1/admin/settings` 和 `falls back to config oauth defaults`，基线约 1000 / 1322 行）各加入 `usage_show_cache_rate: true`、`usage_show_cache_rate_to_users: false`，不改无关契约。再按第 3.1 节实现。

### 步骤 2：前端开关与纯函数

- [ ] `frontend/src/utils/__tests__/featureFlags.spec.ts`：注册名、模式、缺键/未加载、四种显式组合，管理员访问用户视图也用用户规则。`frontend/src/stores/__tests__/app.spec.ts` 的 `createPublicSettings` 补默认，覆盖注入、API 覆盖、强制刷新和 false 保留。
- [ ] `frontend/src/views/admin/__tests__/SettingsView.spec.ts`：复用 `mountView`、`ToggleStub`、基础响应与保存 mock，切到 `admin.settings.tabs.features`，按 testid 定位，验证卡片不依赖渠道监控，子开关禁用和恢复、保存原始值、GET/PUT 回填、两个 store 刷新，不改变已有注册和支付文案断言。
- [ ] 新增 `frontend/src/utils/__tests__/cacheRate.spec.ts`，表驱动验证下表；另对账号 `n=0`、`null`、`n>0` 且 0、极小正值、100、多位小数、`49.99/50/74.99/75` 和两口径相差巨大时的颜色及文案判定。实现第 3.2、3.3、6.3 节纯函数并成对补语言键。

| input | read | creation | image_count | 单条期望 | 目的 |
| ---: | ---: | ---: | ---: | --- | --- |
| 1280 | 98400 | 2100 | 0 | `96.7%` | 演示稿样例 |
| 4200 | 0 | 18500 | 0 | `0%` | 写入非命中 |
| 0 | 0 | 8 | 0 | `0%` | 纯写仍有分母 |
| 120000 | 42 | 0 | 0 | `<0.1%` | 极小正数 |
| 2000 | 1 | 0 | 0 | `<0.1%` | 刚低于阈值 |
| 1999 | 1 | 0 | 0 | `0.1%` | 正好 0.05% |
| 1 | 1 | 0 | 0 | `50.0%` | 普通整数仍有一位 |
| 0 | 5 | 0 | 0 | `100%` | 满命中 |
| 0 | 0 | 0 | 0 | `-` | 无文本或仅输出 |
| -2 | 1 | 0 | 0 | `-` | 分母非正 |
| 1 | 99 | 0 | 1 | `-` | 生图优先排除，即便有文本计数 |

另给相同 `input/read/creation` 加很大的 `output_tokens`、图片 Token 和多个写入 TTL 分桶，结果必须不变。`image_count` 缺失/NULL 视作 0。

### 步骤 3：表格和导出

- [ ] `frontend/src/components/admin/usage/__tests__/UsageTable.spec.ts`：已有 DataTable stub 暴露 `cell-latency`。验证 prop 运行时开关、旧三行仍在、第四行顺序和同一可伸展容器、缺首字/图片、悬停与键盘、三项完整数字、关开关后浮层移除；沿用窄视口定位和原 Token/费用 Tooltip 断言。
- [ ] `frontend/src/views/admin/__tests__/UsageView.spec.ts`：应用 store mock 补可设置的 `cachedPublicSettings`，按用例重置。基于 `aoaToSheet`、`sheetAddAoa`、`exportList` 测管理端默认有列、主关无列、子开关不影响管理、首尾两页值和列对齐、保存中切开关不改变本次导出。按表头找费用列，不删旧数值类型断言。
- [ ] `frontend/src/views/user/__tests__/UsageView.spec.ts`：`UsageTable` 的自定义 stub `props` 补 `showCacheRate`，复用 `appStoreState`。保留原完整英文 CSV 表头断言作为默认关闭用例，双开才在约定位置插列。校验 Blob 文本、各数据行列数、`<0.1%`、`-`、`0%`、防注入、图片历史记录、429、分页期间切换设置。`frontend/src/__tests__/integration/usage-reasoning-effort.spec.ts` 原样回归，不能破坏管理/用户视图字段差异。

### 步骤 4：批量统计与快照

- [ ] 新增 `backend/internal/repository/usage_log_repo_cache_rate_test.go`：复用 `backend/internal/repository/usage_cleanup_repo_test.go` 的 `newSQLMock`。空 ID 无 SQL；多 ID 仅一次 `ExpectQuery`，契约包含 `ANY`、`LEAST`、`FILTER`、`GROUP BY account_id` 和四个固定实参；18 列给不同哨兵，测空比例 / 非空零、缺 ID 补零、晚到 `rows.Err()` 和 Scan 错误。不要只用正则替代 PostgreSQL 行为测试。
- [ ] `backend/internal/repository/usage_log_repo_integration_test.go` 的 `UsageLogRepoSuite` 新增 `TestAccountCacheRateBatch` 和 `TestAccountCacheRateMidnight`，用 `testEntTx`、不同的账号和请求 ID 造第 8.1 节数据。按第 4.1、5.1 节实现后确认投影顺序、边界与原五项。
- [ ] `backend/internal/service/account_usage_service_batch_test.go`：新增实现今日窄接口的局部 stub，记录批量/旧批量/单条调用次数、ID 和 `asOf`；覆盖去重、非正数、空集、单账号、完整空窗口、旧实现、取消和降级。正常批量不得调用旧批量/单条，禁止为缺 ID 补查。`backend/internal/service/account_usage_upstream_errors_test.go` 验证开关开/关、查询失败、错误次数为 0 与缓存率两组字段互不覆盖，零点共用 `todayStart`。
- [ ] 新增 `backend/internal/handler/admin/account_today_stats_cache_test.go`：同 ID 不同顺序规范化、同日命中、TTL 未到但切日 miss、旧 ETag 不能 304、同日相同 ETag 返回 304、失败结果不入缓存、JSON 不含 `dayStart`。用固定时刻调用判定函数，不依赖等待午夜。`backend/internal/handler/admin/custom_admin_key_statistics_test.go` 中 `TestScopedAdminBatchAuthorizationPrecedesETag` 预热为新快照类型，确保命中前鉴权测试仍有效，保留 404、无 ETag、不泄露缓存的断言。
- [ ] 不改 `backend/internal/handler/admin/id_list_utils_test.go` 的稳定键预期、`backend/internal/handler/admin/snapshot_cache_test.go` 的通用行为。回归 `backend/internal/service/gateway_hotpath_optimization_test.go`、`backend/internal/service/grok_free_quota_gate_test.go`、`backend/internal/service/account_usage_window_cost_test.go` 和 `backend/internal/service/custom_admin_key_statistics_test.go`。确认批量对调度和 Grok 的签名及 SQL 无影响。

### 步骤 5：弹窗统计

- [ ] 修改第 4.3 节的内部签名时，`git grep -n 'GetAccountUsageStats' -- '*.go'` 核对明确的替身：`backend/internal/server/api_contract_test.go` 的 `stubUsageLogRepo`、`backend/internal/server/routes/custom_admin_key_statistics_test.go` 的 `scopedRouteStatisticsLogs`、`backend/internal/service/account_usage_service_batch_test.go` 的 `usageBatchLogRepoStub`、`backend/internal/service/account_usage_upstream_errors_test.go` 的 `upstreamErrorUsageLogRepoStub`。同步该 Service 测试两处调用及 `backend/internal/repository/usage_log_repo_integration_test.go` 的两处历史区间调用；后者传固定区间内的 `asOf`。不要改 `GetAccountStatsAggregated` 的桩。
- [ ] 在上一步 SQL mock 文件补 `TestAccountCacheRateSummary`：原查询次序为按日、平均耗时、模型、入站端点、上游端点。只把第二条改为 6 参 19 列，不允许额外统计 SQL。检查无记录、空 `today`、有上游错误但无成功请求、`period`、平均响应不计 NULL。Service 合并错误日期后 `cache_rate` 不丢、活跃天数不变。
- [ ] `UsageLogRepoSuite` 新增 `TestAccountCacheRateSummary`，验证 `days=1` 跨午夜、30 日起点、不同日样本量不等、空集、同 `asOf` 列表与弹窗两窗口完全一致。按第 5.2 节替换原平均响应查询，保留原历史图及各明细。

### 步骤 6：全账号列表和弹窗

- [ ] `frontend/src/views/admin/__tests__/AccountsView.lite.spec.ts`：用已有 `mountView(true, true)` 和 `getBatchTodayStats`，同页 OAuth + Key 原样传不同 `todayStats`；验证默认隐藏今日列仍只拉一次、双隐藏不拉、重新显示、空页、翻页乱序、自动 304、倍率排序带来新 ID 时仅补一次，配额调用次数不随缓存率变化。`DataTableStub` 目前直接渲染 `cell-usage`，测试列隐藏时依据 `columns` 或直接检查调用，不以 stub 强制渲染推断实际列可见性。
- [ ] `frontend/src/components/account/__tests__/AccountUsageCell.spec.ts` 按第 6.2 节分支表参数化；每行只有一组缓存率，顺序 `last_60m` 再 `today`，检查网格与右对齐、空样本隐藏后缀、上游失败但本地有统计、初载/旧值/失败、旧响应、移动懒加载、桌面批量、手动刷新及 `rootRef` 观测；保留 `'-'` 精确断言、A/U 徽章、Grok 不回填、CN/Ollama/OpenCode 互斥、Fable 和原按钮测试。
- [ ] 新增 `frontend/src/components/account/__tests__/AccountCacheRateRows.spec.ts`：三种变体、每行正确窗口、两口径、三项汇总、`n`、空样本、中英文、聚焦/Escape/离开、窄屏、滚动和卸载清理。挂真实 `Teleport` 时查 `document.body` 并 `unmount`，不要把 DOM 残留当通过。
- [ ] `frontend/src/components/account/__tests__/AccountTodayStatsCell.spec.ts`：传含 `cache_rate` 的对象，仍只显示原统计和可选错误，不重复缓存行。`frontend/src/views/admin/__tests__/AccountsView.usageWindowsHint.spec.ts` 继续断言 `admin.accounts.usageWindowsHint` 和唯一 `usage` 列；`AccountsView.priorityColumn.spec.ts` 等列偏好测试不改。
- [ ] `frontend/src/components/admin/account/__tests__/AccountStatsModal.spec.ts`：扩展 `makeStats`，真假 `upstream_errors` 两路径均显示新增四行；`today:null` 仍有近 60m、`n=0`、旧无字段、`period` 真实零、加权值和样本的浮层、快速关闭/换账号、一次 `getStats(id, 30)`、原 4+3+3 卡标题和图表数据集全部保留。

### 8.1 PostgreSQL 验证样本

固定业务时区，示例为 `2026-12-15 00:20:00+08:00`，`todayStart = 2026-12-15 00:00:00+08:00`，`last60mStart = 2026-12-14 23:20:00+08:00`。仓库集成 harness 默认 UTC，可在 UTC 构造同样的本地钟点；另用时区辅助函数单测上海日界，恢复全局时区、禁止并行改时区。精确到 PostgreSQL 微秒；每条记录使用独立 `request_id`。

| 相对业务时间 | input / read / creation | 断言 |
| --- | --- | --- |
| 昨日 23:19:59.999999 | 30 / 50 / 20 | 在 30 天内，不在近 60m 或今日 |
| 昨日 23:20:00 | 0 / 1 / 0 | 在近 60m 起点，命中 100%，不在今日 |
| 今日 00:00:00 | 99 / 0 / 0 | 两窗口均含，命中 0%，`image_count=NULL` 也有效 |
| 今日 00:10:00 | 1 / 99 / 0，`image_count=1` | 不进任何率；仍进原请求、Token、费用、平均耗时 |
| 今日 00:12:00 | 0 / 0 / 0，output=5 | 不进任何率；仍进原业务汇总 |
| 今日 00:20:00 | 0 / 10 / 0 | 单独增加此行验证快照上界，三组缓存率均不变 |

前五行在一个账号：近 60m `n=2, avg=50%, weighted=1%`；今日 `n=1, avg=0%, weighted=0%`；30 天 `n=3, avg=50%, weighted=25.5%`，读/写/未缓存为 `51/20/129`。今日原请求数 3、Token 数 204（未指定的输出为 0）。给昨日行大额费用，今日三行设置不同 `account_stats_cost`（含 NULL）、`account_rate_multiplier`、`total_cost` 和 `actual_cost`，精确断言 `cost/standard_cost/user_cost` 不夹带昨日，不因排除生图下降。`days=1` 时 `period.n=1`、`last_60m.n=2`，旧平均耗时只看报告期。

再分账号覆盖：仅昨日滚动段、仅图片、完全无记录、纯写入、超过 int4 的三字段相加、`00:00` 整点、`01:00` 两下界重合、白天滚动起点晚于今日、报告首日零点及其前一微秒。另造两天有效样本数 `1:3`，第一天全命中、第二天全不命中，报告期主值应为 `25%` 而非 `50%`。用同账号多下游 Key、不同账号同模型验证按 `account_id` 隔离。SQL mock 覆盖 NULL 收取；真库不改 `NOT NULL` 约束来制造数据。

## 9. 执行命令与验收

仓库 `backend/go.mod` 和 `.github/workflows/backend-ci.yml` 要求 Go 1.27.5，前端 CI 为 Node 24、pnpm 9。阶段 1 在 `backend` 目录核对 `go version` 是 `go1.27.5 windows/amd64`；当前 shell 的 Node 为 `v22.23.5`，有 `frontend/node_modules/.bin` 的本地命令，`pnpm`、`docker` 未在 PATH 中找到。阶段 2/3 应先核对实际环境，不私改全局工具、锁文件、CI 或生产配置。以下按 PowerShell、仓库根目录起步，每条串行，失败立即定位；不要并跑重型构建。Go 单测默认每包 60 秒，集成容器可用 300 秒。

### 9.1 阶段 2：每步红绿循环

在对应步骤执行对应组；新增测试名统一包含 `CacheRate`。先跑目标用例，再跑相邻旧用例。单测 `unit` 和集成 `integration` 标签不同。

```powershell
Push-Location backend
go version
go test -p 1 -count=1 -timeout 60s -tags=unit ./internal/service ./internal/handler ./internal/handler/admin ./internal/handler/dto ./internal/server -run 'CacheRate|PublicSettings|UpdateSettingsPartialPayload|UpdateSettingsSubscriptionEnabled|TestAPIContracts'
go test -p 1 -count=1 -timeout 60s -tags=unit ./internal/repository ./internal/service ./internal/handler/admin ./internal/server/routes -run 'CacheRate|GetTodayStats|GetAccountUsageStats|AccountTodayStats|SnapshotCache|ScopedAdmin|WithWindowCostPrefetch|GrokFreeQuota|ClaudeWindowCosts|OpenAIQueriesPreserveRefreshError'
docker info
go test -p 1 -count=1 -timeout 300s -tags=integration -v ./internal/repository -run '^TestUsageLogRepoSuite$/^Test(AccountCacheRate.*|GetAccountTodayStats|GetAccountWindowStats|GetAccountUsageStats.*|AccountUpstreamErrorCounts|ActiveFiveHourResetExcludesPreviousWindowCost)$'
go build -p 1 ./...
Pop-Location
```

`backend/internal/repository/integration_harness_test.go` 的 `TestMain` 需要 Docker 启动隔离 PostgreSQL 和 Redis，容器内只应用仓库原有迁移。非 CI 环境无 Docker 可能 `os.Exit(0)` **整包跳过**。`docker info` 失败就记录阻塞并换到具备 Docker 的隔离环境执行；必须核实 `-v` 出现各新增子用例的 `RUN` 和 `PASS`，不能把退出码 0、无匹配用例、超时或跳过算通过。

```powershell
Push-Location frontend
node --version
pnpm --version
pnpm exec vitest run --minWorkers=1 --maxWorkers=1 src/utils/__tests__/featureFlags.spec.ts src/utils/__tests__/cacheRate.spec.ts src/stores/__tests__/app.spec.ts src/views/admin/__tests__/SettingsView.spec.ts
pnpm exec vitest run --minWorkers=1 --maxWorkers=1 src/components/admin/usage/__tests__/UsageTable.spec.ts src/views/admin/__tests__/UsageView.spec.ts src/views/user/__tests__/UsageView.spec.ts src/__tests__/integration/usage-reasoning-effort.spec.ts
pnpm exec vitest run --minWorkers=1 --maxWorkers=1 src/components/account/__tests__/AccountCacheRateRows.spec.ts src/components/account/__tests__/AccountUsageCell.spec.ts src/components/account/__tests__/AccountTodayStatsCell.spec.ts src/components/admin/account/__tests__/AccountStatsModal.spec.ts src/views/admin/__tests__/AccountsView
pnpm exec vitest run --minWorkers=1 --maxWorkers=1 src/i18n/__tests__
pnpm exec vue-tsc --noEmit
pnpm run build
Pop-Location
```

若本机缺 `pnpm` 但依赖齐全，定向验证可在 `frontend` 目录用 `.\node_modules\.bin\vitest.CMD run ...`、`.\node_modules\.bin\vue-tsc.CMD --noEmit`。实际构建脚本按 `frontend/package.json` 顺序是 `pnpm run check:i18n`、`vue-tsc -b`、`vite build`；可以逐项调用已有本地 `.CMD` 诊断，但不能据此声称已跑 `pnpm run build`。在具备 pnpm 的环境完成正式构建。缺依赖只在准备好的隔离环境用 `pnpm install --frozen-lockfile`，不手改 `backend/internal/web/dist`。

### 9.2 阶段 3：完整回归与性能复核

从根目录重新执行，若未准备好 Docker 或 pnpm，按第 9.1 节明确列为阻塞，不连接生产替代。

```powershell
Push-Location backend
go test -p 1 -count=1 -timeout 60s -tags=unit ./...
docker info
go test -p 1 -count=1 -timeout 300s -tags=integration -v ./...
go build -p 1 ./...
golangci-lint run --timeout=30m ./...
Pop-Location
Push-Location frontend
pnpm run lint:check
pnpm exec vitest run --minWorkers=1 --maxWorkers=1
pnpm run typecheck
pnpm run build
Pop-Location
git diff --check
git diff --cached --check
git diff --name-only d0ed6c925 -- backend/migrations backend/ent frontend/pnpm-lock.yaml backend/go.mod backend/go.sum
git status --short --branch
```

- `frontend/src/i18n/__tests__/localeKeyCompleteness.spec.ts` 校验双语键集、非空和静态调用；`frontend/src/i18n/__tests__/localesNoKeyCollision.spec.ts`、`frontend/src/i18n/__tests__/localesMessageCompile.spec.ts` 还管键碰撞和消息编译，不能只跑 `check:i18n`。`lint:check` 不带自动修复。构建输出按 Vite 配置进入忽略目录，不提交产物。最后一个限定路径的 diff 必须为空。
- 在隔离测试库，使用代表性小页、大页和单个高流量账号相同数据，比对原查询与新查询的 `EXPLAIN (ANALYZE, BUFFERS)`、耗时、行数和临时文件。确认列表只有一个 `usage_logs` 来源和一次分组，弹窗只扩展原耗时扫描，分区表可有多个子分区节点；不能靠断言固定索引计划替代查询次数。评估 `numeric` 逐行除法 CPU、午夜多读不足一小时、响应体随账号数线性增加。不得用新索引、后台汇总或每行请求绕过问题。
- 通过现有权限路径核对正常 batch、同日命中、相同 ETag 304、跨日 miss；受限管理密钥仍逐 ID 授权，不走共享快照。验证列表、弹窗同一 `asOf` 数据相同，实时时允许一个 30 秒快照差，不加轮询强行抹平。
- 人工验收：浅色/深色、中/英文、桌面/窄屏；四种开关组合和刷新后的持久值；管理 Excel 与用户 CSV 实际打开后列序、内容和关闭无列；错误/排行不受影响。分别查看 OAuth、Key、Setup-Token、第三方 Gemini、Vertex、Grok、CN 和纯图账号。确认用量窗口下两行上下堆叠、数字对齐、浮层无遮挡、无样本不显示 `n=`；配额刷新、移动懒加载和今日统计开关均正常。
- 弹窗复核顶部、4+3+3 原卡和所有图表，监控开/关均可看到新增四行；快速切换账号和关闭后无旧数据闪回。交付记录实际运行的命令、环境、失败/阻塞项、SQL 计划和人工结果。回退时可先关 A 总开关；完整回退仅需撤回相应功能代码，旧版本忽略两项 KV，不删数据、不执行迁移。
