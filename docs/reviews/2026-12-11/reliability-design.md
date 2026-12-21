# Runner 恢复与 Council 限额设计

2026-12-14 完成隔离容器验收，2026-12-20 复核当前工作树。详见[复核与验收记录](../2026-12-14/reliability-resume.md)和[当前工作树复核](../2026-12-20/project-resume.md)。
来源：用户明确要求处理 Runner 中断恢复、预算/quorum，并补 Docker 与 race 验证。保持既有未提交改动，使用 `.cache/reliability-20261211/baseline/` 回退本轮差异。

## 冻结验收

- AC-R1：同一数据库只能有一个 Runner 进程持有 OS 排他锁；第二实例不能恢复活跃任务。进程死亡后锁自动释放。
- AC-R2：持锁启动把遗留 running 原子转换为 FAILED/runner_interrupted，完成结果不变；重复查询或重送不得重跑副作用。终态持久化失败返回错误。
- AC-R3：恢复后的 Runner 结果使 Council EXECUTING 收敛 FAILED；正常 shutdown 等待 gRPC 排空再释放锁；稳定幂等请求不能因 Get/Begin 竞争重复执行。
- AC-B1：每次 Deliberate 独立计量；所有 Generate（含无效输出、错误响应中已知 Usage、Judge 修复）经过共享入口。恰好达限阻止下一次，超额不返回计划；并发在途调用允许完成并计量。
- AC-B2：正 quorum 为成功提案席位数，零保持原全成功要求；不足立即停止。别名保留原配置位置；失败 proposer 对应 reviewer 不再拖垮降级；没有独立互审结果不能生成计划。
- AC-B3：服务器与账户 factory 共用 COUNCIL_QUORUM/MAX_INPUT_TOKENS/MAX_OUTPUT_TOKENS/MAX_COST_MICROS；零为未设置，非法/负值启动失败。MaxRounds 不增加循环，网页装饰配置不作为有效策略。
- AC-V1：全量 Go、vet、现有 smoke，相关包 race；构建三应用镜像并在独立 Compose 项目执行 HTTPS/登录/RBAC/审批 smoke。不得使用生产数据库或真实模型凭据。

## 实现阶段

1. Runner：数据库旁 OS 文件锁（Windows LockFileEx / Unix flock），成功持锁后显式恢复事务；锁持续到进程结束。Store Complete 先持久化再缓存；Begin 后复查终态。单机 V1，无自动重放或自动文件恢复。
2. Council：运行局部带锁 meter，经 Context 传递给共享 Generate 入口；保留并发提案。quorum 过滤并保留原别名，预算错误优先。配置在启动时验证并传给两种 factory。
3. 验证与独立复核：Windows 子进程锁/中断测试，Linux 容器 race，隔离 Compose；更新报告与 brain。

## 选择、上限与风险

- 选 OS 锁而非超时/PID 猜测或分布式 lease：单机数据库只允许一个执行者，异常退出自动释放锁，拒绝第二活跃进程。锁文件保持固定、不删除，数据库规范路径决定锁位置。
- 已在途模型调用无法预知最终用量，所以这里是根据已知用量停止后续调用，不是严格费用预留。未知价格模型的费用估算可为零，应配 Token 上限。
- 中断可能留下部分文件/命令副作用，只返回明确失败并要求审查；不盲目恢复或重试。
- 基线为当前工作区；不提交、推送或部署。临时 Docker 栈只使用测试凭据和独立卷，验收后清理本轮资源。

## 工作清单

- [x] Runner 回归与定向验证。
- [x] Council 预算、最低提案数与配置验证。
- [x] 独立复核，修复三处边界问题并补充回归测试。
- [x] Go 测试、静态检查、Linux 竞态检测、Docker 构建与隔离验收，归档实际结果。
