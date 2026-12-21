import {expect, test} from '@playwright/test'

test('the guide, keyboard controls and static stage selector work on a narrow screen', async ({page}) => {
  await page.setViewportSize({width: 360, height: 800})
  await page.emulateMedia({reducedMotion: 'reduce'})
  await page.goto('/')
  await page.getByRole('button', {name:'使用指南'}).click()
  await expect(page.getByRole('dialog')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(page.getByRole('dialog')).not.toBeVisible()
  await expect(page.getByRole('button', {name:'播放演示'})).toHaveCount(0)
  const approval = page.getByRole('button', {name:/人工批准/})
  await approval.click()
  await expect(approval).toHaveAttribute('aria-pressed', 'true')
  await expect(page.locator('.floor-signal')).toHaveText('04')
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(360)
  await page.getByRole('link', {name:'创建协商任务'}).click()
  await expect(page.getByRole('link', {name:'登录账户'})).toBeVisible()
})

test('reviews named events and binds approval to the current plan before execution', async ({page}) => {
  const task = {
    id:'review', state:'AWAITING_APPROVAL', requirement:'调整就绪检查', plan_version:1, approval_hash:'hash-1',
    plan:{version:1, commands:null, patches:[{path:'ready.go',unified_diff:'+ ready'}],
      verification_commands:[{executable:'go', args:['test','./...'], work_dir:'.', timeout_seconds:30}]},
  }
  const posts: string[] = []
  await page.route('**/api/v1/auth/me', route => route.fulfill({json:{data:{subject:'reviewer',roles:[],permissions:['task:*']}}}))
  await page.route(/\/api\/v1\/tasks\/review(?:\/|$)/, route => {
    const request = route.request()
    const url = new URL(request.url())
    if (url.pathname.endsWith('/events')) {
      const body = url.searchParams.get('after') === '0'
        ? 'id: 1\nevent: task.created\ndata: {}\n\nid: 2\nevent: state.changed\ndata: {"state":"REVIEWING"}\n\n'
        : ': heartbeat\n\n'
      return route.fulfill({contentType:'text/event-stream',body})
    }
    if (request.method() === 'POST') {
      posts.push(url.pathname)
      if (url.pathname.endsWith('/approve')) {
        expect(request.postDataJSON()).toEqual({plan_version:2,approval_hash:'hash-2'})
        return route.fulfill({json:{data:{...task,approved:true}}})
      }
      task.state = 'SUCCEEDED'
    }
    return route.fulfill({json:{data:task}})
  })
  await page.goto('/tasks/review')
  await expect(page.getByText('匿名互审')).toBeVisible()
  await page.getByText('ready.go').click()
  await expect(page.getByText('+ ready')).toBeVisible()
  await expect(page.getByText('验证命令')).toBeVisible()
  const confirm = page.getByRole('checkbox')
  const approve = page.getByRole('button',{name:'批准并执行'})
  await expect(approve).toBeDisabled()
  await confirm.check()
  await expect(approve).toBeEnabled()
  task.plan.version = task.plan_version = 2
  task.approval_hash = 'hash-2'
  await page.getByRole('button',{name:'刷新'}).click()
  await expect(page.getByText('hash-2')).toBeVisible()
  await expect(confirm).not.toBeChecked()
  expect(posts).toHaveLength(0)
  await confirm.check()
  await approve.click()
  await expect(page.getByText('已完成')).toBeVisible()
  expect(posts).toEqual(['/api/v1/tasks/review/approve','/api/v1/tasks/review/execute'])
})
