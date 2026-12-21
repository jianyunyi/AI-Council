# Runner 恢复与 Council 限额验收

2026-12-14 完成[原计划](../2026-12-11/reliability-design.md)的本地验收。验证对象为分支 `codex/fix-provider-response-limit` 上基于 `7919ac5d` 的工作区，包含未提交改动。未发布镜像或部署到生产环境。

## 复核发现与回归结果

| 范围 | 修复前的现象 | 修复后验证 |
| --- | --- | --- |
| AC-R1 数据库所有权 | 硬链接可让同一文件对应两把锁 | `AcquireOwner` 拒绝多硬链接、非普通文件和悬空链接。可解析的符号链接与目标共用锁。子进程持锁时第二实例失败，进程被终止后可重新持锁。 |
| AC-R2、R3 中断恢复 | 工作区移动后重送已恢复的请求返回 HTTP 502，任务停在 `EXECUTING` | `ExecuteApprovedPlan` 先读取终态。工作区原位及移动两种情况均返回 HTTP 409 和 `runner_interrupted`。重读 Council 数据库得到 `FAILED`。用有效审批哈希重复发送同一请求两次，文件内容保持不变。 |
| AC-B1 已知用量 | 已解码的 HTTP 200 响应没有正文时，四条适配路径丢失请求 ID 和用量 | OpenAI Responses、OpenAI 兼容聊天、Anthropic、DeepSeek 均保留请求 ID 和用量，同时返回 `ErrInvalidOutput`。兼容聊天回归中，一个席位成功，另一个空结果报告 4 个输入 Token。最低提案数为 1、上限为 3 时仍返回 `ErrBudgetExceeded`。 |
| AC-B2、B3 提案与配置 | 核对最低提案数和两套模型来源 | 验证默认全员成功、部分席位失败时原别名保留、排除失败席位互审、缺少独立互审时停止。环境和账户两种来源使用同一套限额。以负数 `COUNCIL_QUORUM` 启动 Council 容器时进程按预期拒绝启动。 |

## AC-V1 执行记录

- Windows 上 `go test ./... -count=1` 通过 34 个含测试的包。`go vet ./...` 和 `git diff --check` 通过。Windows 进程互斥、异常退出、硬链接用例通过。系统未授予创建符号链接的权限，该用例在 Windows 跳过，在 Linux 容器中单独确认通过。
- Linux 容器对下列范围运行竞态检测，17 个含测试的包通过。扩展原位工作区重送用例后，又在 WSL Ubuntu 以 `-p 2` 重跑相同范围并通过。

```sh
go test -race -p 1 ./internal/runner/... ./internal/transport/... ./internal/council/... ./internal/provider/... ./internal/e2e ./cmd/council-server -count=1
go test -race -v ./internal/runner/idempotency -run '^TestOwner' -count=1
```

- PowerShell 7.4.13 运行 `deploy/verify-compose-build-config.ps1` 和 `deploy/tests/contract.ps1`，构建配置、部署、预检及健康检查契约均通过。
- 默认构建访问 Docker Hub 与 GCR 的标签元数据超时。临时 Dockerfile 用本地 BuildKit 记录的摘要固定 Go 1.26、Node 22 Alpine 和 distroless，Go 与 Node 从 DaoCloud 镜像源解析。构建上下文只包含构建所需的源码及依赖清单。生产 Dockerfile 保持原样。Linux amd64 构建所得镜像 ID 前缀为 Web `d3b16911225b`、Runner `9068c85f6f59`、Council `061a40e3c4a3`。
- Compose 项目 `aicouncil-reliability-20261214` 使用独立数据卷、空工作区、随机测试凭据和本地自签名证书，清空继承的模型凭据。仅在 `127.0.0.1` 发布 28080 和 28443。Prometheus v3.16.0 通过临时覆盖文件使用同版本镜像源。
- 首次启动和重启 Runner 后各运行一次仓库原有的 `deploy/smoke-test.ps1`。两次 HTTPS 首页及健康检查、登录、管理员用户与角色接口、工作区注册、内部指标和未审批执行返回 403 均通过。自签名证书使用 `-SkipCertificateCheck`，未验证公共证书信任链。Prometheus 的 Council 抓取目标显示 `up`。
- 在运行中的测试容器内启动第二个 Runner，确认进程因无法获得同库排他锁退出。实际 Compose 重启测试覆盖正常重启。异常终止和遗留 `running` 的恢复通过子进程测试及 SQLite、gRPC 集成测试验证。
- 验收后按项目标签核对并移除 5 个容器、5 个卷和 3 个网络，复查均无残留。移除本轮应用及监控镜像标签、测试凭据和证书。未清理其他项目或共享构建缓存。

## 使用限制

- 运行期间需保持数据库和锁文件路径稳定。中断可能已产生部分文件或命令副作用，须核查后另开流程。
- 预算按已知用量计量，已获准的并发请求可能使最终用量超过上限。未知价格的模型建议同时配置 Token 上限。模型回归使用测试响应，未调用真实付费模型。
