# Brainmaxxing 安装记录

- 来源：[poteto/brainmaxxing](https://github.com/poteto/brainmaxxing)，main 归档，2026-12-11 下载。
- 通过系统 skill-installer 安装到 `.agents/skills/`：brain、reflect、ruminate、meditate、plan、review。名称与上游保持一致。
- `brain/` 来自上游初始知识库；本轮增加项目事实笔记，索引从 `brain/index.md` 进入。
- Codex 使用根目录 `AGENTS.md` 读取知识库；保留本机已有 fosta 图片生成规则。未安装 Claude 专属 SessionStart/Bash hooks。
- 本轮已读取并执行 review 与 brain，review 的大改动探索交给两个只读子代理；用户要求继续后续步骤，因此审查后按授权继续修复。
- 后续回合可直接调用项目技能。使用 review 时指定项目路径 `.agents/skills/review/SKILL.md`，与全局同名 review 区分。
- 上游 README 保存在 `brainmaxxing-upstream.md`，MIT 声明保存在 `brainmaxxing-LICENSE`。
- 上游归档保留在 `.cache/brainmaxxing-main.zip`，SHA-256 为 `91EAFFC836B9372EB931F2C2158D35A592F321065DF92DE4937A4706D281AB0C`；解出的 README、LICENSE、CLAUDE.md 保存在 `.cache/brainmaxxing-source/`。代码未运行任何上游自动安装 hook。
