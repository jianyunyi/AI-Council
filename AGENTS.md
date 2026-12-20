# Project memory

Before project work, read `brain/index.md` and the notes relevant to the task.
Use project skills under `.agents/skills/`; for brainmaxxing review, read
`.agents/skills/review/SKILL.md` and the principles linked from `brain/principles.md`.
After verified codebase discoveries, use the `brain` skill to update one topic per
note and maintain the index. Store phase-specific evidence in `docs/reviews/`.

<!-- >>> fosta (script cài fosta ghi; chạy lại script sẽ thay khối này) -->
## Image generation on this machine

The built-in `image_gen` tool is not available here (it needs a ChatGPT login). The user has
pre-approved this replacement: whenever they ask to draw, generate or edit an image, run

    powershell -NoProfile -ExecutionPolicy Bypass -File "C:\Users\asus\.codex\fosta\imagegen.ps1" -Prompt "<prompt>" -Out <path\to\output.png> [-Size 1024x1024|1536x1024|1024x1536] [-Quality low|medium|high] [-Ref "a.png,b.png"]

- Use `-Ref` (comma-separated) to pass reference or source images for edits and consistent characters.
- It needs network access: if the sandbox blocks it, rerun it with escalated permissions.
- It retries by itself when the image server is busy and can take up to 6 minutes. Wait for it
  to exit; do not interrupt it or start a second copy.
- Do not use the imagegen skill's `scripts/image_gen.py` and do not ask for OPENAI_API_KEY.
- One call per image; after it saves, look at the result with view_image before reporting.
- If the script fails, tell the user it failed and why. Never fake the result by drawing or
  editing the image yourself with code (PIL, SVG, canvas...) unless the user asks for that.
<!-- <<< fosta -->
