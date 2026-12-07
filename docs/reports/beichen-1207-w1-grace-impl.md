# 问题 17 北辰模型扫描缺失修复

2026-12-07。基线为 `a837cd1`（0.30.6），实现分支为 `codex/beichen-1207-w1-grace`。

## 实现与验收

- **目录。** 目录最近成功及型号最近出现都在 72 小时内时，临时失败可沿用同一 Key 版本和分组下的证据。完整清单确认缺席时立即退出当前覆盖，目录记录在三次确认后停用。缺少完整性证据的清单只能确认本次确实看到的型号。HTTP 401/403、`GROUP_NOT_ALLOWED`、停用、换 Key 与换组仍会立即挡住旧证据。
- **报价。** 上次成功时间与报价生效时间分别起算 72 小时，取较早时点。宽限要求同一 Key 版本、分组、已生效倍率版本和报价生效范围，并在下一次高峰计费切换时结束。明确拒绝、无组、身份或规则冲突会写入失效快照。普通档和稳定报价依旧按原条件判断。
- **状态。** 能力接口和教师概览新增可选的 `catalog_grace`、`catalog_last_success_at`、`price_grace`、`price_last_success_at`。参考报价有效期随实际可用范围返回，刷新成功后省略宽限字段。学校预配渠道的有效报价计数也使用当前报价判断。
- **账务。** 参考价、派发和用量预算共用同一套选价。`beichen_dispatch_quote` 保存原版费率、倍率和上次成功时间。按宽限价实际扣分时，`pricing_detail` 同样记录 `price_grace` 和 `price_last_success_at`。合成用例中，报价已过期且距上次计费成功 24 小时的调用，输入 10,000 Token、输出 2,500 Token，分别按 120 和 240 积分／百万 Token 计算，实扣 1.8 积分。另一用例在采价恢复后才结算，仍使用派发时的旧版本。

沿用现有数据结构，只在读价时选择可用证据，并把当笔报价记入现有 JSON 字段。原快照截止时间仍给历史账单使用，当前手动价继续按派发时间选择。常规派发保留与网关发送确认相同的时钟来源，额度试算也保留对只有价格记录的旧数据的读取能力。

## 改动文件

| 范围 | 文件 |
| --- | --- |
| 目录与报价查询 | `internal/infrastructure/db/beichensql/evidence.go`、`internal/infrastructure/db/beichensql/quote.go` |
| 目录、资格和参考价 | `internal/catalog/beichen_capabilities.go`、`internal/catalog/beichen_student_offers.go`、`internal/catalog/beichen_student_prices.go`、`internal/catalog/binding_route.go`、`internal/catalog/published_protocols.go`、`internal/catalog/sync_runner.go` |
| 北辰同步和教师概览 | `internal/beichen/account_rate.go`、`internal/beichen/catalog_difference.go`、`internal/beichen/derived_prices.go`、`internal/beichen/overview.go`、`internal/beichen/panel.go`、`internal/beichen/panel_account_sources.go`、`internal/beichen/site_sync_status.go`、`internal/beichen/sync.go`、`internal/beichen/web_session.go`、`internal/beichen/website_key.go` |
| 网关报价和账务 | `internal/usage/beichen_ledger.go`、`internal/usage/gateway_quota.go` |
| PostgreSQL 回归 | `internal/api/http/beichen_refresh_grace_postgres_test.go`、`internal/api/http/student_usage_acceptance_postgres_test.go`、`internal/beichen/activation_actions_postgres_test.go`、`internal/beichen/billing_refresh_postgres_test.go`、`internal/beichen/catalog_quality_postgres_test.go`、`internal/beichen/credential_switch_postgres_test.go` |
| 文档与交付 | `README.md`、`docs/API_DOCUMENTATION.md`、`docs/DATABASE.md`、`docs/TESTING_AND_TROUBLESHOOTING.md`、`docs/reports/beichen-1207-w1-grace-impl.md` |

## 验证

使用 Go 1.23.12 和独立的本机 PostgreSQL 17.12。全仓测试另启用独立的渠道迁移测试库。采价响应、渠道 Key 和学生调用均为测试夹具。依赖专用 Redis 实例的用例按测试自带条件跳过。

| 命令 | 结果 |
| --- | --- |
| `gofmt -w <本次改动的 Go 文件>` | 通过 |
| 定向 PostgreSQL 回归（见下方命令） | 通过。覆盖目录与报价期限、明确拒绝、身份变化、报价档位、高峰截止、精确扣分及旧路径回归 |
| 旧派发和额度试算回归（见下方命令） | 通过。包含并发发布手动价、额度试算及 HTTP、SSE、WebSocket 中断 |
| `go test ./internal/catalog ./internal/beichen ./internal/controlplane` | 最终代码复跑通过 |
| `go test ./...` | 通过，退出码 0 |
| `go vet ./...` | 通过，退出码 0 |
| `git diff --check` | 通过，改动路径均为后端及相关文档 |

```powershell
go test ./internal/api/http ./internal/beichen -run 'Test(Beichen(CatalogRefreshGraceHTTP|PriceRefreshGraceHTTP|BillingGroupRefresh)|EnableRequiresCurrentKeyCatalog|CatalogQualityAliasCRUDAndRebind|RebindRequiresCurrentKeyCatalog|ScheduledWebsitePrices)Postgres$' -count=1 -v
go test ./internal/usage ./internal/dataplane -run 'Test(BeichenDispatchKeepsCommittedPricePostgres|GatewayQuotaPostgres|ReworkTransports)$' -count=1 -v
```

## 风险与未完成项

- 计费中断时，北辰上游有可能已更改尚未读到的费率。本地账务会按派发保存的报价入账，官网回执可用于核对差额。
- 已有明确失效记录、缺少身份依据或高峰边界无法确认的报价，可能需要新一轮成功同步才能恢复。已有授权还需满足发布、探活与普通档报价条件。
- 本轮为后端实现和本地验证。前端页面是否展示提示、学校服务上的实际型号恢复和线上回执留待部署后核对。本次提交不含前端或迁移。
