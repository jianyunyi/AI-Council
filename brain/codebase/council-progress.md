# Council progress

- Real Workflow must satisfy `app/task.ProgressingWorkspaceCouncilPort`; its callback signature is `func(string) error`.
- `council.Progress` is a type alias so its method matches that interface.
- REST persists completed stages: ANALYZING, PROPOSING, REVIEWING, JUDGING, REDTEAM, AWAITING_APPROVAL.
- Success may arrive from REDTEAM; legacy ports may still return from ANALYZING.
- A stage callback after user cancellation returns context.Canceled; error handling preserves CANCELLED.
- Production lifecycle E2E asserts the interface, persisted stage sequence, manual approval, execution and verification.
- JSON artifact type errors expose schema field/type/offset; raw overflow numbers must stay out of errors.
