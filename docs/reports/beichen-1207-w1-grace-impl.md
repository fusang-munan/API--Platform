# 问题 17 北辰模型扫描缺失修复（返工版）

2026-12-07 至 2026-12-08。基线为 `a837cd1`（0.30.6），分支为 `codex/beichen-1207-w1-grace`。第一版 `deeb8ed` 经独立审查否决；本报告对应返工后的新提交，保留原分支和历史提交。

## 结论

审查报告的两项 P1 和四项 P2 均已处理。目录和报价宽限不再依赖错误文本或旧数据推断，而由同步事务写入的持久临时失败证据触发；明确拒绝、冲突、换 Key 和换组会持续阻断，直到同一身份取得新的有效证据。网关在向上游写出第一字节前重新确认已选 Key 修订、分组、目录和可结算报价，确认失败可自动换路或拒绝，实际发送后的结算固定在当次快照。

## 逐条返工

### P1-1 已失效旧报价在后续 503 后复活

- 新增 `internal/beichen/price_refresh.go`。计费同步只在明确临时失败时写 `maintenance_state` 的 `beichen_price_grace/<credential_id>`，内容绑定凭据修订、快照生效时间、分组、倍率版本、失败时间、上次成功时间和截止时间。
- 明确拒绝、倍率冲突、缺组等写 `beichen_price_invalidation/<credential_id>`。失效标记持续挡住旧快照，后续 503 不会清除它；同一身份成功采价后才清除宽限和失效标记。
- 宽限要求原报价 `expires_at` 已过，且临时失败时间位于原截止之后。未过期报价只走普通价；旧数据里倍率已陈旧但没有显式宽限标记的，后续 503 不能创建宽限。
- 高峰截止在失败保存时按 Key 的报价计算一次并写入标记，读取端不再按绑定展开分钟序列。

### P1-2 派发前换 Key、换组或报价变化

- `ModelRoute`、网关 `route` 和 `CallRoute` 增加 `credential_revision`、`group_id`、`price_snapshot_at`、`price_upstream_version`、`price_multiplier_version`、`price_school_version`。
- `StartAttempt` 在事务内 `FOR SHARE` 锁定 Key 行，完全匹配上述身份字段，并要求 `CatalogAuthReady`、当前型号目录和可结算报价；条件使用 `IS NOT DISTINCT FROM`，空分组、空快照和空学校版本也不能在派发前被悄悄替换。
- `PrepareDispatch` 再确认一次，并把确认后的报价写入 `beichen_dispatch_quote`；额度试算、派发记录和结算使用同一份快照。未确认报价不写入实际派发，不会产生无金额的 `pending_review`。
- 旧派发路径没有 `CredentialRevision` 时仍按当次实际候选重新计算报价；有修订的路线只在最终候选确认后保留快照。候选变化时 `ErrBeichenRouteChanged` 触发换路，最终候选的 Key、分组、报价和结算一致。
- 真实网关回归覆盖：换 Key 修订、换分组、报价消失、冲突后 503、未过期 503，以及健康备用线路重新选路。

### P2-1 目录宽限到期后仍可派发

- 网关线路证据增加 `CatalogError` 和 `CatalogGraceAt`；`CatalogPending`、目录错误和实际派发使用同一套目录结论。
- 目录宽限到期、Key 级目录超过 30 分钟且无有效宽限、型号自身超过 72 小时或完整扫描确认缺席时，线路不再进入网关候选。
- 已存在的仅官网记录保留到首次 Key 同步，但不能作为学生新申请的可添加线路；列表、准入和网关对这一状态使用不同但明确的资格结论。

### P2-2 未确认目录证据激活旧型号

- `recordBeichenCatalogFailure` 只有 408/425/429、5xx 或网络错误才写 `beichen_catalog_grace/<credential_id>`；401/403、`GROUP_NOT_ALLOWED` 和停用不写。
- 没有完整分页证据的成功响应只更新本次实际看到型号的 `last_seen_at`，把 `catalog_complete_at` 置空并清除本轮错误，但保留 `last_success` 和其他型号的宽限。
- `CatalogModelCurrentSQL` 同时要求型号自身观察和 Key 级目录成功仍在有效期；部分扫描不能让未出现的旧型号恢复。完整扫描才清除宽限并执行缺席确认。

### P2-3 完整手动价误标报价宽限

- `priceGraceUsedSQL` 要求存在宽限且完整手动价没有覆盖整笔报价；参考价、能力、派发快照和结算按实际选价标记。
- 完整手动价不显示 `price_grace`/`price_last_success_at`，派发 `beichen_dispatch_quote` 不带宽限标记，实际来源保持 `teacher_manual_price`。

### P2-4 高峰规则逐绑定扫描

- 高峰截止只在计费失败保存时计算一次，读端 SQL 只读取保存的 `valid_until`；`PanelQuoteJoinsSQL` 和 `GraceDispatchSnapshotSQL` 不再包含 `generate_series`。
- 新增高峰截止单元测试，覆盖普通时段、进入/离开高峰、纽约夏令时回拨重复小时、春季跳时缺口和未知时区。

## 改动文件

| 范围 | 文件 |
| --- | --- |
| 持久宽限证据 | `internal/beichen/price_refresh.go`、`internal/beichen/panel.go`、`internal/beichen/sync.go` |
| 目录与报价 SQL | `internal/infrastructure/db/beichensql/evidence.go`、`internal/infrastructure/db/beichensql/quote.go` |
| 目录、资格和网关证据 | `internal/catalog/beichen_capabilities.go`、`internal/catalog/model_availability.go`、`internal/catalog/published_protocols.go`、`internal/catalog/sync_runner.go` |
| 派发确认和账务 | `internal/dataplane/gateway.go`、`internal/dataplane/proxy_usage.go`、`internal/usage/beichen_ledger.go`、`internal/usage/correlation.go`、`internal/usage/gateway_quota.go` |
| PostgreSQL 回归 | `internal/api/http/beichen_refresh_grace_postgres_test.go`、`internal/beichen/billing_refresh_postgres_test.go`、`internal/beichen/catalog_quality_postgres_test.go`、`internal/beichen/price_refresh_postgres_test.go`、`internal/beichen/price_refresh_test.go`、`internal/dataplane/beichen_refresh_grace_gateway_postgres_test.go`、`internal/dataplane/beichen_activation_test.go`、`internal/dataplane/proxy_usage_test.go`、`internal/beichen/postgres_test.go`、`internal/controlplane/provider_catalog_postgres_test.go` |
| 文档 | `README.md`、`docs/API_DOCUMENTATION.md`、`docs/DATABASE.md`、`docs/TESTING_AND_TROUBLESHOOTING.md`、`docs/reports/beichen-1207-w1-grace-impl.md` |

## 验证

环境：Go 1.23.12、本机隔离 PostgreSQL 17.12、模拟北辰上游和测试 Key。未连接生产库、真实供应商或真实 Key；未新增迁移，未修改 frontend 或 `VERSION`。

| 命令 | 结果 |
| --- | --- |
| `gofmt -w <本次改动的 Go 文件>`；随后 `gofmt -l <同一组文件>` | 无输出，格式通过 |
| `go test ./internal/catalog ./internal/beichen ./internal/controlplane` | 通过 |
| `go test ./...` | 通过，退出码 0；包含 `api/http`、`beichen`、`catalog`、`controlplane`、`dataplane`、`usage` 及迁移测试 |
| `go vet ./...` | 通过，退出码 0 |
| `git diff --check` | 无空白错误；无 frontend、`VERSION` 或迁移改动 |

定向回归已执行并通过，关键命令如下：

```powershell
go test ./internal/api/http -run 'TestBeichen(CatalogRefreshGraceHTTP|CatalogRefreshPartialAndDefinitiveFailuresHTTP|PriceRefreshGraceHTTP)Postgres$' -count=1 -v
go test ./internal/beichen -run 'Test(BeichenPriceGraceRejectsDefinitiveAndEarlyFailuresPostgres|BeichenBillingGroupRefreshPostgres|PeakGraceDeadline|BeichenGraceSQLDoesNotExpandMinuteSeries)$' -count=1 -v
go test ./internal/dataplane -run 'TestBeichenGateway(RejectsPreDispatchRouteChange|ReroutesAfterPreDispatchRouteChange|RejectsExpiredCatalogAndInvalidPrice)Postgres$' -count=1 -v
```

覆盖到的关键断言：

- 目录临时失败 1、24、71 小时仍可用，72 小时隐藏；401/403、`GROUP_NOT_ALLOWED` 和停用立即阻断；部分扫描不恢复旧型号，也不清除其他型号的宽限。
- 报价原有效期未过时不进入宽限；过期后临时失败可宽限；冲突、明确拒绝或旧陈旧倍率在后续 503 后仍阻断；带宽限的真实网关扣分按快照金额计算，完整手动价不带宽限标记。
- 真实网关派发前换 Key、换组、目录过期、报价消失均不放行；健康备用线路可重新选路并按备用 Key 的价格结算。
- 高峰截止一次计算，SQL 无 `generate_series`；夏令时回拨和春季跳时边界的单元测试通过。

## 风险与未完成项

- 72 小时宽限内北辰可能已调整官网单价；本地严格按派发快照入账，官网回执仍用于核对差额。
- 旧数据若只有错误文本、没有持久宽限标记，会按“证据不足”处理，需要一次成功采价才能恢复宽限；这是为避免旧失效报价复活而有意保守。
- 仅官网目录的既有线路可继续派发到首次 Key 同步，但不能作为新申请的可添加线路；这是保留既有授权、避免把未确认 Key 目录当作新证据的折中。
- 本轮只验证隔离库和模拟上游。学校服务实际部署、真实页面展示、线上回执和真实 Key 行为仍需部署后核对。依赖专用 Redis 的用例按测试条件执行，未连接生产 Redis。
- 未修改前端、`VERSION` 或数据库迁移；没有新增表或列。

## 提交

提交身份按仓库约定设置为 `look-back-lysj <3597536534@qq.com>`。本报告随返工提交一并提交，未 amend `deeb8ed`。
