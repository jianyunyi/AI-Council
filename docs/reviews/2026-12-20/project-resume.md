# 当前工作树复核

2026-12-20 在分支 `codex/fix-provider-response-limit`、提交 `7919ac5d` 基线上复核。本轮改动已收口为提交 `678b93a`，尚未部署。

## 本次验证

| 检查 | 结果 |
| --- | --- |
| `go test ./... -count=1` | 通过，全部 Go 包 |
| `go vet ./...` | 通过 |
| Linux `-race` | 通过，Runner、Transport、Council、Provider、E2E 范围 |
| 部署脚本契约 | 通过，包含 preflight 与 health 合约 |
| Compose 配置校验 | 通过，使用 `deploy/validate-compose.ps1` |
| Web Vitest | 通过，16 个测试文件、66 个用例 |
| Web 生产构建 | 通过，Next.js 编译、类型检查和静态页面生成通过 |
| Playwright E2E | 通过，6 项浏览器用例，包括登录、审批流程和 RBAC |
| UI 视觉图 | 1536×1024 当前首页浏览器截图，见 [ai-council-ui-visual.png](ai-council-ui-visual.png) |
| Docker Desktop | 2026-12-20 启动成功，Linux Engine 29.8.1 可连接；本轮没有启动 AI Council 容器 |

## 容器验证依据

2026-12-14 的隔离 Compose 验收记录见[阶段报告](../2026-12-14/reliability-resume.md)。现存日志包括镜像构建阶段、五个服务健康启动和 Runner 中断集成测试。该轮使用本地镜像源与固定摘要的临时 Dockerfile，独立项目名、测试卷、自签名本地证书和随机凭据。2026-12-20 重启 Docker 后仅确认 Engine 可用，没有重建或重新运行 Compose smoke。

## 范围与限制

本次验证覆盖 Runner 恢复、Council 预算/quorum、Provider 用量计量、部署脚本契约，以及当前 Web 工作树。预算基于已知模型用量，并发中已经开始的请求可能在超过上限后才结束。Runner 中断不重放命令或补丁，执行过的工作区需要人工检查。

工作区还含有 Web、Studio、资源文件等未提交内容。本记录的 Web 结果覆盖 `pnpm test`、`pnpm build` 和 `pnpm e2e`，不代表对所有 Studio 资源做了独立设计审查。
