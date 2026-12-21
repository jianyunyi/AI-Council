'use client'

import {Activity, ClipboardList, FileCode2, RefreshCw, SquareTerminal} from 'lucide-react'
import {useCallback, useEffect, useRef, useState} from 'react'
import {approveTask, executeTask, getTask} from '@/lib/api'
import type {Command, ExecutionPlan, Task} from '@/lib/types'
import {subscribe, type CouncilEvent} from '@/lib/events'
import {useAuth} from '../auth-session'
import {ApprovalPanel} from './approval-panel'

const states: Record<string, string> = {
  DRAFT: '草稿', ANALYZING: '分析需求', PROPOSING: '独立提案', REVIEWING: '匿名互审',
  JUDGING: '裁判决策', REDTEAM: '风险审查', AWAITING_APPROVAL: '等待人工批准',
  EXECUTING: '正在执行', VERIFYING: '正在验证', REPLANNING: '重新规划',
  SUCCEEDED: '已完成', FAILED: '任务失败', CANCELLED: '已取消',
}
const eventLabels: Record<string, string> = {
  'task.created': '任务已创建', 'approval.created': '已获批准', 'approval.rejected': '已拒绝执行',
}

function eventLabel({event, state}: CouncilEvent) {
  if (event === 'state.changed' && state) return states[state] ?? state
  return eventLabels[event] ?? event
}

function Commands({title, items}: {title: string; items?: Command[] | null}) {
  if (!items?.length) return null
  return <div className="plan-section"><h3>{title}</h3>
    {items.map((command, index) => <div className="command-item" key={index}>
      {command.purpose && <p>{command.purpose}</p>}
      <code>{[command.executable, ...(command.args ?? [])].map(arg => JSON.stringify(arg)).join(' ')}</code>
      <small>工作目录 {command.work_dir || '.'} · 超时 {command.timeout_seconds ? command.timeout_seconds + ' 秒' : '未指定'}</small>
    </div>)}
  </div>
}

function Items({title, items}: {title: string; items?: string[] | null}) {
  return items?.length ? <div className="plan-section"><h3>{title}</h3>
    <ul>{items.map((item, index) => <li key={index}>{item}</li>)}</ul>
  </div> : null
}

function Plan({plan}: {plan: ExecutionPlan}) {
  return <section className="card form-stack">
    <div className="section-heading"><h2><FileCode2/>执行计划</h2><code>v{plan.version}</code></div>
    {Boolean(plan.patches?.length) && <div className="plan-section"><h3>文件变更</h3>
      {plan.patches?.map(patch => <details className="diff" key={patch.path}>
        <summary>{patch.path}</summary>
        {patch.before_hash && <p>原文件哈希 <code>{patch.before_hash}</code></p>}
        <pre>{patch.unified_diff}</pre>
      </details>)}
    </div>}
    <Commands title="执行命令" items={plan.commands}/>
    <Commands title="验证命令" items={plan.verification_commands}/>
    <Items title="计划验收标准" items={plan.acceptance}/>
    <Items title="恢复策略" items={plan.recovery}/>
    {!plan.recovery?.length && <p className="empty-copy">计划未提供恢复步骤。</p>}
  </section>
}

export function TaskWorkbench({id}: {id: string}) {
  return <TaskDetail key={id} id={id}/>
}

function TaskDetail({id}: {id: string}) {
  const auth = useAuth()
  const [task, setTask] = useState<Task>()
  const [events, setEvents] = useState<CouncilEvent[]>([])
  const [connected, setConnected] = useState(true)
  const [error, setError] = useState('')
  const [submitError, setSubmitError] = useState('')
  const [busy, setBusy] = useState(false)
  const revision = useRef(0)
  const submitting = useRef(false)

  const refresh = useCallback(async () => {
    if (submitting.current) return
    const current = ++revision.current
    try {
      const result = await getTask(id)
      if (current === revision.current) {
        setTask(result)
        setError('')
      }
    } catch (err) {
      if (current === revision.current) setError(err instanceof Error ? err.message : '无法加载任务')
    }
  }, [id])
  useEffect(() => {
    void refresh()
    return () => { revision.current++ }
  }, [refresh])

  const loaded = Boolean(task)
  useEffect(() => {
    if (!loaded) return
    return subscribe(id, batch => {
      setEvents(previous => [...previous, ...batch])
      if (batch.some(item => item.event !== 'task.created')) void refresh()
    }, setConnected)
  }, [id, loaded, refresh])

  const approved = Boolean(task?.approved)
  const allowed = !error && (auth.isDesktop || (auth.can('task:execute') && (approved || auth.can('task:approve'))))
  async function approve() {
    if (submitting.current || !allowed || !task?.approval_hash || !task.plan_version || task.plan?.version !== task.plan_version) return
    const current = ++revision.current
    submitting.current = true
    setBusy(true)
    setSubmitError('')
    try {
      if (!approved) {
        const result = await approveTask(id, task.plan_version, task.approval_hash)
        if (revision.current !== current) return
        setTask(result)
        if (!result.approved || result.approval_hash !== task.approval_hash || result.plan_version !== task.plan_version) {
          throw new Error('审批结果与当前计划不符，请刷新后核对。')
        }
      }
      const result = await executeTask(id)
      if (revision.current === current) setTask(result)
    } catch (err) {
      setSubmitError(err instanceof Error ? err.message : '提交失败，请检查任务状态。')
      submitting.current = false
      if (revision.current === current) void refresh()
    } finally {
      submitting.current = false
      setBusy(false)
    }
  }

  if (!task) return <div className="state-panel">
    <h1>任务详情</h1><code>{id}</code>
    {error ? <><p role="alert">{error}</p><button className="secondary" onClick={refresh}><RefreshCw/>重试</button></> : <p role="status">正在读取任务…</p>}
  </div>
  const awaiting = task.state === 'AWAITING_APPROVAL'
  const plan = task.plan
  const report = task.verification
  const completePlan = Boolean(plan && plan.version === task.plan_version && task.approval_hash && task.plan_version)
  return <div className="operation-page">
    <header className="operation-band">
      <div><h1>任务详情</h1><p><code>{task.id}</code></p></div>
      <div className="button-row">
        <span className={'status-chip' + (task.state === 'FAILED' ? ' status-chip--disabled' : '')} aria-live="polite">
          {awaiting && approved ? '已批准，等待执行' : states[task.state] ?? task.state}
        </span>
        <button className="secondary" onClick={refresh} disabled={busy}><RefreshCw/>刷新</button>
      </div>
    </header>
    {error && <p role="alert">{error}</p>}
    <div className="operation-plane">
      <div className="stack">
        <section className="card form-stack">
          <h2><ClipboardList/>任务需求</h2>
          <p className="task-requirement">{task.requirement}</p>
          <Items title="验收标准" items={task.acceptance}/>
          {task.workspace_id && <p className="field-hint">工作区 <code>{task.workspace_id}</code></p>}
        </section>
        {plan && (task.approval_hash || plan.commands?.length || plan.patches?.length || plan.verification_commands?.length) ? <Plan plan={plan}/> : null}
        {submitError && <p role="alert">{submitError}</p>}
        {awaiting && (completePlan ? <ApprovalPanel key={[task.plan_version,task.approval_hash,approved,allowed].join('/')}
          hash={task.approval_hash!} version={task.plan_version!} busy={busy} approved={approved}
          allowed={allowed} onApprove={approve}/> : <p role="alert">计划版本或审批哈希不完整，请刷新任务。</p>)}
        {report && <section className="card form-stack">
          <h2><SquareTerminal/>执行结果</h2>
          {report.status && <p>{report.status}</p>}
          {report.error_code && <p role="alert">{report.error_code}</p>}
          {report.steps?.map((step,index) => <div className="command-item" key={index}>
            <code>{step.name}</code><small>{step.status} · 退出码 {step.exit_code ?? 0} · {step.duration_ms ?? 0} ms</small>
          </div>)}
          {report.actual_diff && <details className="diff"><summary>实际文件变更</summary><pre>{report.actual_diff}</pre></details>}
        </section>}
      </div>
      <aside className="card form-stack event-panel">
        <div className="section-heading"><h2><Activity/>事件时间线</h2><span className="muted">{events.length} 条</span></div>
        {!connected && <p role="alert">事件暂时不可用，可手动刷新任务状态。</p>}
        {!events.length && connected && <p className="empty-copy">等待任务事件…</p>}
        <ol className="timeline" aria-live="polite">{events.map(event => <li key={event.id}>
          <span>{eventLabel(event)}</span><small>#{event.id}</small>
        </li>)}</ol>
      </aside>
    </div>
  </div>
}
