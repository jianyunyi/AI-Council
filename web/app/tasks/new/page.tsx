'use client'
import {FormEvent,useEffect,useState} from 'react'
import Link from 'next/link'
import {ArrowRight, Check, Circle, FolderPlus, ListChecks, ShieldCheck, SlidersHorizontal} from 'lucide-react'
import {useRouter} from 'next/navigation'
import {createTask,createWorkspace,listWorkspaces,startTask} from '@/lib/api'
import {getDesktopRuntime} from '@/lib/desktop'
import {desktopBridge} from '@/lib/desktop-bridge'
import {RequestIssue} from '@/components/request-issue'
import type {Workspace} from '@/lib/types'

export default function NewTask(){
 const router = useRouter()
 const [requirement, setRequirement] = useState('')
 const [acceptance, setAcceptance] = useState('')
 const [workspaces, setWorkspaces] = useState<Workspace[]>([])
 const [workspaceID, setWorkspaceID] = useState('')
 const [loadingWorkspaces, setLoadingWorkspaces] = useState(true)
 const [loadError, setLoadError] = useState<Error>()
 const [error, setError] = useState<Error>()
 const [taskLink, setTaskLink] = useState('')
 const [busy, setBusy] = useState(false)
 useEffect(() => {
   let active = true
   async function load() {
     try {
       let available = await listWorkspaces()
       const bridge = desktopBridge()
       if (bridge) {
         try {
           const status = await bridge.status()
           if (active && status.state === 'ready' && status.workspace && !available.some(item => item.root === status.workspace)) {
             const registered = await createWorkspace('.')
             available = [registered, ...available]
           }
         } catch { /* API workspaces remain available when the local runtime is stopped. */ }
       }
       if (active) {
         setWorkspaces(available)
         setWorkspaceID(available.find(item => item.access !== 'viewer')?.id ?? '')
       }
     } catch (err) {
       if (active) setLoadError(err instanceof Error ? err : new Error('无法加载工作区'))
     } finally {
       if (active) setLoadingWorkspaces(false)
     }
   }
   void load()
   return () => { active = false }
 }, [])

 async function submit(event: FormEvent) {
   event.preventDefault()
   if (busy || !ready) return
   setBusy(true)
   setError(undefined)
   setTaskLink('')
   try {
     const task = await createTask({
       workspaceId: workspaceID, requirement,
       acceptance: acceptance.split(/\r?\n/).map(line => line.trim()).filter(Boolean),
     })
     const link = (getDesktopRuntime() ? '/tasks/view?id=' : '/tasks/') + encodeURIComponent(task.id)
     setTaskLink(link)
     await startTask(task.id)
     router.push(link)
   } catch (err) {
     setError(err instanceof Error ? err : new Error('任务提交失败'))
     setBusy(false)
   }
 }

 const checks = [
   {label: '选择工作区', done: Boolean(workspaceID)},
   {label: '填写需求', done: Boolean(requirement.trim())},
   {label: '填写验收标准', done: Boolean(acceptance.trim())},
 ]
 const ready = checks.every(check => check.done)
 return <div className="operation-page">
   <header className="operation-band">
     <div><h1>新建任务</h1><p>描述你希望完成的改动，以及如何验证结果。</p></div>
     <Link className="text-link" href="/workspaces"><FolderPlus/>管理工作区</Link>
   </header>
   <form className="operation-plane" onSubmit={submit}>
     <section className="card form-stack">
       <label>工作区
         <select required value={workspaceID} onChange={event => setWorkspaceID(event.target.value)} disabled={busy || loadingWorkspaces || !workspaces.length}>
           <option value="">{loadingWorkspaces ? '正在加载工作区…' : '请选择已注册工作区'}</option>
           {workspaces.map(workspace => <option key={workspace.id} value={workspace.id} disabled={workspace.access === 'viewer'}>
             {workspace.root}{workspace.access === 'viewer' ? '（只读）' : ''}{workspace.dirty ? '（Git 有未提交更改）' : ''}
           </option>)}
         </select>
       </label>
       {loadError ? <RequestIssue error={loadError}/> : !loadingWorkspaces && !workspaces.length &&
         <p role="status">尚未注册工作区。请先<Link href="/workspaces">选择工作区</Link>，桌面版还需启动本地服务。</p>}
       {workspaces.length > 0 && workspaces.every(item => item.access === 'viewer') && <p role="status">当前工作区均为只读，请联系所有者授予编辑权限。</p>}
       <label>需求<textarea required disabled={busy} value={requirement} onChange={event => setRequirement(event.target.value)}
         rows={5} placeholder="例如，为服务增加就绪检查接口，保留现有的健康检查行为。"/></label>
       <label>验收标准<textarea required disabled={busy} value={acceptance} onChange={event => setAcceptance(event.target.value)}
         rows={4} placeholder="每行一条，例如&#10;服务就绪时返回 200&#10;现有测试全部通过"/></label>
     </section>
     <aside className="stack">
       <section className="card form-stack">
         <h2><ListChecks/>提交前检查</h2>
         <ul className="check-list">{checks.map(({label, done}) => <li key={label} className={done ? 'done' : ''}>
           {done ? <Check aria-hidden="true"/> : <Circle aria-hidden="true"/>}
           <span className="sr-only">{done ? '已满足' : '待完成'}</span>{label}
         </li>)}</ul>
         <p className="context-note"><ShieldCheck/>分析只生成计划。确认命令和文件变更后，由你批准执行。</p>
         {error && <RequestIssue error={error}/>}
         {taskLink && <div>{busy && <p role="status">模型正在协商，完成后会自动进入详情。</p>}
           {!getDesktopRuntime() && <Link className="text-link" href={taskLink} target="_blank" rel="noopener">在新标签页查看任务进度 <ArrowRight/></Link>}
         </div>}
         <button type="submit" disabled={busy || loadingWorkspaces || !ready}>
           {busy ? taskLink ? '正在协商…' : '正在启动…' : '开始协作分析'}<ArrowRight aria-hidden="true"/>
         </button>
       </section>
       <details className="card policy">
         <summary><SlidersHorizontal/>协商参数示例</summary>
         <p id="policy-info">以下示例值不会提交。提案通过门槛由服务端设置，当前不支持多轮迭代。</p>
         <div className="field-pair">
           <label>Quorum<input type="number" value="2" readOnly aria-describedby="policy-info"/></label>
           <label>最大轮次<input type="number" value="2" readOnly aria-describedby="policy-info"/></label>
         </div>
       </details>
     </aside>
   </form>
 </div>
}
