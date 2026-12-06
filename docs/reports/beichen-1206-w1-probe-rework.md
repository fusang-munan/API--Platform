# 北辰探活 PR #70 独立审查返工

基线提交为 `4266a7b`，审查要求六项返工和两项非阻断清理。本文对应当前分支 `codex/beichen-1206-w1-probe`，版本号仍由主控统一发布。

## P1-1 迁移持锁扫表

`0096_beichen_probe_route_health.sql` 已删除两条普通 `CREATE INDEX`。迁移事务只增加四个可空列并创建 `beichen_probe_failed_three_days`，不扫描历史行。索引补建语句保留为迁移文件注释：

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS beichen_probe_usage_route_observations
  ON beichen_probe_usage (provider_id, credential_id, model, protocol,
    credential_revision, evidence_since, dispatched_at)
  WHERE terminal_result IS NOT NULL OR (retry_at IS NOT NULL AND status_code >= 300);

CREATE INDEX CONCURRENTLY IF NOT EXISTS beichen_probe_usage_upstream_request
  ON beichen_probe_usage (provider_id, upstream_key_id, upstream_request_id)
  WHERE upstream_key_id IS NOT NULL AND upstream_request_id IS NOT NULL;
```

维护人员应在迁移提交后的独立维护窗口先核对索引不存在，再分别执行两条语句。`CONCURRENTLY` 不能放在事务块内，任一索引失败可单独重试，不影响已提交的列和函数。索引未建时功能可用，历史量增长后查询会逐步变慢。并发建索引失败会留下无效索引，先检查 `pg_index.indisvalid`，执行 `DROP INDEX CONCURRENTLY` 删除无效索引后重建，再确认 `indisvalid=true`。

回归 `TestProbeRouteHealthMigration0096MetadataOnlyPostgres` 在 2 万行隔离表上执行迁移，断言四列和函数存在、迁移耗时低于 3 秒、没有创建两条查询索引。实测迁移约 0.14 秒。

## P1-2 复测解除网关 401 保护

失败复测不再覆盖已有 `gateway_rejected=true`。只有状态 2xx 且没有协议错误的真实通过会写入新的干净 detail，并同步清除对应线路的分组拒绝标记。凭据版本或证据边界变化后，旧拒绝不延续。

回归 `TestGatewayRejectionSurvivesFailedProbeUntilVerifiedPassPostgres` 按“一次真实通过 → 网关 401 → 探活复测仍 401 → 复测通过”顺序断言：前两次拒绝派发，复测仍拒绝时标记保留，只有最终通过恢复派发并清除标记。

## P1-3 升级后历史通过证据丢失

线路“曾通过”不再只读 `upstream_probes.last_passed_at`。同一供应商、凭据、型号、协议、凭据版本、证据起点和分组内，尝试表的成功终态作为持久回退；快照通过和尝试通过取较新者。协议的用量解析冲突不覆盖已经从上游取得的成功协议结果。

回归 `TestUpgradeUsesAttemptSuccessAfterSnapshotPassWasClearedPostgres` 构造“旧成功只留在尝试表、最新快照为 404 且 `last_passed_at` 为空”。网关派发、绑定就绪、教师能力可用均保持通过，且教师逐线诊断仍显示最新 404。

## P2-4 跨零点误计失败日

`beichen_probe_usage.dispatched_at` 在实际发出请求前写入，预算仍按 `checked_at` 的预留时刻归属。三日函数和补写查询使用 `COALESCE(dispatched_at,checked_at)`，历史行没有新列值时兼容回退。尝试必须来自探活任务，明确本地结果不计入。

回归 `TestProbeFailureDaysUseActualDispatchAcrossMidnightPostgres` 构造两天真实失败和一条零点前预留、零点后派发的失败。按预留日会被误判为连续三天；按实际派发日不降级。补入真实的第三天失败后才降级。

## P2-5 坏 Key 让上次探活前进

本地无法解密 Key 时不再写 `upstream_probes`，因此页面最近上游探活时间保持原值。本地失败写入尝试表的独立终态，`dispatched_at` 为空，不计共享预算和批次 32 次；探活 GET/概览任务的 `local_failures[]` 返回凭据、型号、协议、错误码和检测时间。

回归 `TestLocalUnreadableKeyDoesNotRefreshLastProbePostgres` 先生成真实通过，再破坏 Key 密文并执行手动探活。断言上游结果时间不变、没有新的派发时间、本地失败独立出现。

## P2-6 宽限期显示探活通过

教师逐绑定 JSON 增加 `probe_grace`。宽限线路仍返回 `probe_state=passed` 和 `dispatch_ready=true`，同时保留最新 `probe` 的真实失败状态、时间与原因。页面状态显示“可用 · 最近一次失败，宽限中”，并在型号摘要和逐线路诊断列出最近失败时间及具体原因。正常通过、确认失败和等待首次探活仍使用原文案。

前端回归“宽限线路仍显示可用并同时展示最近一次真实失败”核对摘要、失败时间、HTTP 401 原因和逐线路文案。后端 `TestUpgradeUsesAttemptSuccessAfterSnapshotPassWasClearedPostgres` 同时断言 `ProbeGrace=true` 与最新 404 可见。

## 非阻断清理

- `README.md` 的“探活过期”改为“探活证据不足”。
- `BeichenSchoolModels.vue` 删除“过去 7 天内曾探活通过”的旧提示和对应时间窗判断；宽限显示改由后端线路证据驱动。
- 33 条续跑用例除总数外，逐个核对全部预期型号都存在、每个都真实派发过，少返回型号会失败。

## 第二轮复审

- **已复测网关拒绝不再重复派发。** 续批的完成条件改为“拒绝标记不存在，或本轮已经开始后存在带真实 HTTP 状态的探活尝试”。旧网关拒绝仍会进入手动复测，本轮已经完成复测的线路不会再次进入待处理集合；学生调用在任务期间产生的网关拒绝也不会被误当成探活复测。新增 33 个型号持续 401 的回归，断言两批共派发 33 次、每个型号一次、任务完成。
- **本地解密失败不进入续跑上游写入。** 续跑终态查询排除 `dispatched_at IS NULL`、无 HTTP 状态且为 `credential_unreadable` 的本地行；本地失败继续从尝试表读取并保留在 `local_failures[]`。新增首次失败后的续跑恢复查询回归，断言快照仍为旧的真实 200、时间不变、本地诊断仍存在且没有新增 0/credential_unreadable 快照。
- **宽限线路不抢占健康备线参考价。** 学生线路诊断增加 `probe_grace`；宽限线路保持 `dispatch_eligible=true` 供网关使用，但 `stable=false`、原因标为 `probe_degraded`。学生参考报价只取最新探活通过且稳定报价的线路；同协议多个健康线路继续按原优先级。数据面既有用例“首选 503、备线 200”现在断言首选为宽限、备线为稳定，学生报价取备线费率。
- **断言恢复。** 写入故障补写用例重新断言 `deferred=false`；预算耗尽用例断言下次时间正好是下一个北京时间零点；迁移说明补齐并发索引失败后的 `indisvalid` 检查、`DROP INDEX CONCURRENTLY` 和重建确认。

## 隔离库复验

使用新的本机 PostgreSQL 测试库、独立 schema 和模拟上游执行。重点命令：

```powershell
$env:NEBULA_TEST_POSTGRES='postgres://nebula_test@127.0.0.1:PORT/nebula_test?sslmode=disable'
go test ./internal/beichen -run 'Test(ManualProbe|GatewayRejection|UpgradeUsesAttemptSuccess|ProbeFailureDaysUseActualDispatch|LocalUnreadableKey|BeichenProbe|Probe|BindingRouteBlocksConfirmedBeichenFailures|CatalogAuthFailureBlocksGateway|GroupDenialExpires)' -count=1
go test ./internal/infrastructure/db -run TestProbeRouteHealthMigration0096MetadataOnlyPostgres -count=1
go test ./internal/catalog ./internal/api/http ./internal/infrastructure/db -run 'Test(.*(Probe|StudentOffer|BindingRoute).*|BeichenStudentOffersAcrossRolesPostgres)$' -count=1
```

前端在独立副本执行 `npm run typecheck` 和 `npm test -- BeichenSchoolModels TeacherProviders`，两个文件 122 项通过。完整结果见提交说明和 PR 更新。

本轮复验结果：`go build ./...` 通过；探活定向集全部通过，约 47 秒；迁移 2 万行用例 0.14 秒通过；目录和 HTTP 定向集通过；前端类型检查通过，122 项测试通过；`git diff --check` 无错误。

第二轮复审复验：33 个型号持续 401 时两批共派发 33 次，每个型号只复测一次，任务完成；本地失败续跑未写入上游快照且 `local_failures` 保留；数据面“首选 503、备线 200”用例确认首选 `probe_grace=true/stable=false`，学生报价取备线；探活定向集、目录、HTTP、数据面和迁移用例通过；前端类型检查及 122 项测试继续通过。

## 第三轮复审

- **Key 换代边界。** 续批用本轮尝试判定“网关拒绝线路已复测”时，必须同时匹配当前 `credential_revision`、`group_id`、`evidence_since` 和派发时间边界。旧 Key、旧分组或缺少证据字段的迟到尝试一律视为未复测。
- **新增回归。** 33 个型号先处于旧 Key 的网关拒绝证据，其中一个型号存在本轮开始后完成但属于旧 Key 版本的 401 尝试。换 Key 并刷新目录后，断言新 Key 下 33 个型号各真实派发一次，第二批继续跑完才进入 `completed`。常规 33 型号持续 401 用例仍为总共 33 次、每型号一次。

## 仍需线上确认

- 教师“立即探活”和供应商“重新探活”两个入口是否在页面显示真实派发时间，坏 Key 是否只显示本地诊断而不刷新探活时间。
- 北辰真实流水是否稳定返回单个规范 `X-Client-Request-ID`，以及供应商、Key、请求号和型号能否唯一匹配。
- 0096 两条索引在生产历史表上的维护窗口和最终大小；未建索引不应影响功能，只影响查询耗时。
- 宽限线路仍必须经过真实网关授权、报价和项目范围校验；本分支没有连接生产库或使用真实供应商密钥。
