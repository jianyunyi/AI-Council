# 审查问题与修复方案

更新：2026-12-11；当前：ISSUE-001–004 已修复并验证，两项后续任务未关闭。

1. ISSUE-001（S0，错误）：不同 workspace ID 可分别注册父子路径，子目录文件可从父工作区读取。根因是只检查 canonical_root 相等。修复为 SQLite 事务中的双向 filepath.Rel 包含检查；同事务插入，失败关闭。检查 Register→Resolve→ReadWorkspaceContext、两种顺序、并发和兄弟目录。AC-002。
2. ISSUE-002（S1，错误）：DeepSeek、Anthropic 将 Message 直接编码成 Role/Content。修复共享字段 JSON 标签；三适配器 HTTP 出站体回归。AC-003。
3. ISSUE-003（S1，错误）：命名函数类型导致真实 Workflow 不满足 ProgressingWorkspaceCouncilPort；接通后 REST 成功检查又拒绝 REDTEAM。修复签名与完成检查；真实 E2E 要求阶段事件和审批执行闭环。AC-004。
4. ISSUE-004（S2，错误）：UnmarshalTypeError 在 int 溢出时携带响应原始数字，并通过 council_failed 传出。修复仅保留字段/类型/偏移；覆盖 proposal 和 judge repair。RedTeam/PeerReview 没有整数，不构造不适用的溢出组合。AC-005。
5. ISSUE-005（S1，错误，后续）：持久化 running 记录在中断重启后持续返回 already in progress。单独设计 interrupted→failed 的恢复契约，禁止自动重跑副作用命令。多进程场景需 owner/lease。
6. ISSUE-006（S2，规格缺口，后续）：Meter.Allows、QuorumMet 只有 helper 测试，未接入 Workflow。独立定义运行级计量、超额停止及 quorum 语义，再做集成测试。

每项采用 A（推荐）：根因边界修复，最小维护面；B：保留现状并文档化风险。001–004 选择 A，来源为用户“审查并继续”的修复授权。005–006 保留可复现发现，不将其视作发布通过。

执行顺序：失败测试→共享边界修复→定向回归→全量回归→独立复核。
回退：按 project-design.md 的开工快照核对，只恢复本轮修改。

## 修复结果

- ISSUE-001 已验证关闭：注册事务及存量启动拒绝通过定向回归；独立复核 Accept，跨数据库连接并发专项 20 轮通过。
- ISSUE-002 已验证关闭：三个适配器原始出站请求体均使用小写消息字段。
- ISSUE-003 已验证关闭：真实阶段事件和审批执行闭环通过；独立复核发现 CANCELLED 被覆盖，追加成功/Provider 失败两条回归并修复回调与错误分支。
- ISSUE-004 已验证关闭：proposal 和 judge repair 溢出回归通过；Provider APIError 的上游正文不在此修复范围。
- ISSUE-005、006 保留后续状态，不把代码修复通过视作整个项目已经具备发布条件。
- 首次测试：消息字段、目录顺序/并发、整数溢出、Workflow 接口均按预期 FAIL；首次实现后定向回归 PASS。
- 返工 1：ISSUE-001 追加存量冲突失败测试，实现启动拒绝后 PASS。
- 返工 2：ISSUE-003 取消覆盖回归先 FAIL，修复后持久化终态断言 PASS。
- 最终：全量 Go 测试 -count=1 和 go vet 退出 0。
