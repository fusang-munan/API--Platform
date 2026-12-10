# 问题 17 北辰模型扫描缺失修复（收缩报价宽限）

2026-12-08。基线为 `a837cd1`（0.30.6），分支为 `codex/beichen-1207-w1-grace`。`deeb8ed` 和 `5d1888f` 均被独立审查否决；本报告对应新提交，按复验意见彻底移除报价宽限，只保留目录宽限。

## 结论

报价严格恢复原有 `expires_at` 时效：过期报价不进入列表、准入、派发或结算，计费刷新失败也不会把仍在有效期内的报价提前置为失效。目录宽限保留 72 小时，但只由明确的临时中断开启；401/403、`GROUP_NOT_ALLOWED`、停用、换 Key/换组立即阻断，部分扫描只刷新实际看到的型号，宽限到期后列表、准入和网关使用同一截止。

## 返工内容

### 报价宽限完全移除

- 重写 `internal/infrastructure/db/beichensql/quote.go`：`PanelQuoteCurrentSQL` 只等于原始新鲜度条件；`PriceJoinsSQL` 只读取派发时刻当前价；`DispatchSnapshotSQL` 只使用 `beichen_dispatch_quote_at`。
- 删除 `internal/beichen/price_refresh.go`、`price_refresh_postgres_test.go`、`price_refresh_test.go`，不再写 `beichen_price_grace`/`beichen_price_invalidation`。
- 删除 `price_grace`、`price_last_success_at` 相关结算、派发和展示字段；`beichensql.KeyEvidenceSQL` 不再读取价格宽限标记。
- `PrepareDispatch` 不再有 `currentGraceQuote` 回退；有修订的北辰线路没有确认报价时直接拒绝，未确认报价不会写入实际派发。
- 保留派发前 Key 修订、分组、目录、快照时间、上游版本、倍率版本和学校版本的确认，防止换 Key/换组错扣；这些确认不依赖价格宽限。

### 计费 503 不提前失效普通报价

- `saveBillingObservation` 的临时计费失败只记录 `prices` 数据集错误，不标记倍率陈旧、不写失效快照。仍在 `expires_at` 内的普通报价继续可用。
- 明确拒绝、规则冲突、官网目录空清单仍按原规则失效；这些不是报价宽限，而是确定性的价格不可用证据。
- 计费恢复并取得新价后正常写入新版本；旧派发仍按当时保存的快照结算。

### 完整手动价优先于用量推算价

- `confirmedBeichenQuote.ready()` 先判断完整手动价，再判断 `derived_from_usage`；完整手动价四项费率齐全时不因同线路存在推算价被拒绝。
- 真实网关回归确认完整手动价返回 200、仅发送一次，并按 `teacher_manual_price` 结算；推算价不能覆盖手动价。

### 目录宽限保留并修正

- 只有 408/425/429、5xx 或网络错误写 `beichen_catalog_grace/<credential_id>`；401/403、`GROUP_NOT_ALLOWED`、停用不写。
- `Complete=false` 的成功扫描只更新实际看到型号的 `last_seen_at`，只清本轮错误，不更新 `catalog_complete_at`，不执行缺席确认，不清除目录拒绝或宽限。
- 403 后即使部分扫描看到其他型号，也不会恢复原型号；只有完整成功扫描能清除拒绝证据。
- 目录 `last_success`/`last_seen_at` 或宽限截止到期后，师生列表、准入和网关派发同时阻断；仅官网目录的既有线路可继续派发到首次 Key 同步，但不能作为新申请的可添加线路。

## 改动文件

| 范围 | 文件 |
| --- | --- |
| 严格报价和派发 | `internal/infrastructure/db/beichensql/quote.go`、`internal/infrastructure/db/beichensql/evidence.go`、`internal/usage/beichen_ledger.go`、`internal/usage/gateway_quota.go` |
| 计费刷新和面板 | `internal/beichen/panel.go`、`internal/beichen/sync.go` |
| 目录、资格和展示 | `internal/catalog/beichen_capabilities.go`、`internal/catalog/beichen_student_offers.go`、`internal/catalog/beichen_student_prices.go`、`internal/catalog/sync_runner.go` |
| 测试 | `internal/api/http/beichen_refresh_grace_postgres_test.go`、`internal/beichen/billing_refresh_postgres_test.go`、`internal/beichen/scheduled_prices_postgres_test.go`、`internal/dataplane/beichen_refresh_grace_gateway_postgres_test.go` |
| 文档 | `README.md`、`docs/API_DOCUMENTATION.md`、`docs/DATABASE.md`、`docs/TESTING_AND_TROUBLESHOOTING.md`、`docs/reports/beichen-1207-w1-grace-impl.md` |

## 验证

环境：Go 1.23.12、隔离 PostgreSQL 17.12、模拟北辰上游和测试 Key。未连接生产库、真实供应商或真实 Key；未新增迁移，未修改 frontend 或 `VERSION`。

| 命令 | 结果 |
| --- | --- |
| `gofmt -w <本次改动的 Go 文件>`，随后 `gofmt -l` | 通过，无输出 |
| `go test ./internal/catalog ./internal/beichen ./internal/controlplane` | 通过 |
| `go test ./...` | 通过，退出码 0 |
| `go vet ./...` | 通过，退出码 0 |
| `git diff --check` | 通过，无 white-space 错误；无 frontend、`VERSION` 或迁移改动 |

关键回归命令：

```powershell
go test ./internal/api/http -run 'TestBeichenCatalogRefresh(Grace|PartialAndDefinitiveFailures)HTTPPostgres$' -count=1 -v
go test ./internal/beichen -run 'TestBeichenBillingGroupRefreshPostgres$' -count=1 -v
go test ./internal/dataplane -run 'TestBeichenGateway(HonorsStrictPriceExpiry|RejectsPreDispatchRouteChange|ReroutesAfterPreDispatchRouteChange)Postgres$' -count=1 -v
```

覆盖断言：目录 1/24/71/72 小时边界、401/403/`GROUP_NOT_ALLOWED`、部分扫描不恢复旧型号且保留其他型号宽限、403 后部分扫描不恢复原型号、目录到期网关拒绝；过期报价拒绝、未过期报价在计费 503 后仍可用、完整手动价优先于推算价；派发前换 Key/换组、报价消失和健康备用线路重新选路；账本按最终候选快照结算。

## 风险与未完成项

- 报价刷新失败或过期期间，型号可能暂时从默认列表/准入消失；这是严格时效的预期结果，不再用旧价计费。
- 目录宽限期内上游仍可能改变目录；完整扫描确认缺席后立即移除，未确认的旧证据最多保留 72 小时。
- 仅官网目录的既有线路是保留既有授权的特例，不能作为新申请的可添加线路。
- 本轮只验证隔离库和模拟上游。学校服务实际部署、真实页面展示、线上回执和真实 Key 行为仍需部署后核对。
- 依赖专用 Redis 的用例按测试自带条件执行，未连接生产 Redis。

## 提交

提交身份为 `look-back-lysj <3597536534@qq.com>`，未 amend 既有提交。
