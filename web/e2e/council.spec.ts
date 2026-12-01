import {test, expect} from '@playwright/test'

test('authenticated task setup exposes manual approval workflow', async ({page}) => {
  const login = await page.request.post('/api/v1/auth/login', {
    data: {subject: 'admin', password: 'e2e-admin-password'},
  })
  expect(login.status()).toBe(200)

  await page.goto('/tasks/new')
  await expect(page.getByRole('heading', {name: '新建任务'})).toBeVisible()
  await expect(page.getByRole('button', {name: '开始协商'})).toBeVisible()
  await page.getByLabel('需求', {exact: true}).fill('add ready endpoint')
  // The criteria editor (4ba7ec7) labels each row 验收标准 N; row 1 is the first criterion.
  await page.getByLabel('验收标准 1', {exact: true}).fill('tests pass')
  // Quorum is intentionally not rendered: the create-task API does not accept
  // quorum/max-rounds parameters yet, so the new-task page hides the control
  // by design (see web/app/tasks/new/page.tsx). Assert absence instead of a
  // value so this test still catches a regression if the control reappears
  // before the backend supports it.
  await expect(page.getByRole('spinbutton', {name: 'Quorum'})).toHaveCount(0)
  expect((await page.request.get('/api/v1/workspaces')).status()).toBe(200)
})
