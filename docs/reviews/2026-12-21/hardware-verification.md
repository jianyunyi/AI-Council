# Windows 实机验证

2026-12-21 在 Windows 主机当前提交上执行。未启动或修改生产环境。

## 通过

- Windows `go test ./... -count=1` 全包通过。
- Windows `go vet ./...` 通过。
- Ubuntu WSL2（Go 1.26，Linux amd64）对 Runner、Transport、Council、Provider、E2E 和 Council Server 执行 `go test -race -p 2 ... -count=1`，17 个含测试包通过。
- Web Vitest 16 个文件、66 项通过；Next.js 生产构建通过。
- Windows Edge Playwright E2E 6 项通过（1 分 24 秒）。
- `deploy/validate-compose.ps1` 通过。
- `deploy/tests/contract.ps1` 通过：部署脚本、预检和健康检查契约通过。

第一次 Windows 全量 Go 测试与其他检查并行运行时，`TestExecutorRunsArgvWithoutShell` 的 `cmd /c` 子进程超过 5 秒超时。定向用例随后通过，停止并行负载后再次运行全量测试也通过；没有改动测试或生产代码。

## Docker Desktop 实启阻塞

- Docker Desktop 4.93.0 当前无法启动 Linux Engine。后端日志报告 Secrets Engine 无法将 `C:\Users\asus\AppData\Local\docker-secrets-engine\engine.sock` 重命名为 `.stale`，Windows 返回“文件无法访问”。
- PowerShell 将该路径识别为不可访问的 reparse point；`fsutil reparsepoint query` 与 `Get-Acl` 均返回错误 1920。Docker Desktop Service 处于 stopped 状态，普通用户无法打开服务句柄。
- 确认 Docker 进程未运行且该目录仅含 `engine.sock` 后，尝试保留并改名整个目录；Windows 仍返回“文件无法访问”，原目录未变更，也未重置 Docker Desktop 数据。
- 因 Engine 未启动，没有执行 Compose 镜像构建、服务健康检查、HTTP smoke 或 Runner 容器重启验收。Compose 配置与部署脚本契约检查不依赖 Engine，已分别通过。
- 下一步需先由主机侧恢复 Docker Desktop Secrets Engine，再运行隔离 Compose 项目的启动、health、smoke 和 Runner 重启检查。未对该不可访问路径执行删除或重置。

## 复现命令

```powershell
go test ./... -count=1
go vet ./...
pwsh -NoProfile -File deploy/validate-compose.ps1
pwsh -NoProfile -File deploy/tests/contract.ps1
```

```sh
go test -race -p 2 ./internal/runner/... ./internal/transport/... ./internal/council/... ./internal/provider/... ./internal/e2e ./cmd/council-server -count=1
```
