'use client'
import {RequestIssue} from '@/components/request-issue'
import {FolderOpen, FolderPlus, Plus, Users} from 'lucide-react'
import {useCallback,useEffect,useMemo,useState} from 'react'
import {createWorkspace,deleteWorkspaceShare,listWorkspaceShares,listWorkspaces,putWorkspaceShare,searchWorkspaceMembers} from '@/lib/api'
import {Workspace,WorkspaceShare} from '@/lib/types'
import {desktopBridge} from '@/lib/desktop-bridge'

export default function Workspaces(){
 const bridge=desktopBridge()
 const [loadError, setLoadError] = useState<Error>()
 const [shareError, setShareError] = useState<Error>()
 const [loadingShares, setLoadingShares] = useState(false)
 const [path,setPath]=useState(''),[message,setMessage]=useState(''),[busy,setBusy]=useState(false),[loadingWorkspaces,setLoadingWorkspaces]=useState(true)
 const [workspaces,setWorkspaces]=useState<Workspace[]>([]),[selectedID,setSelectedID]=useState(''),[shares,setShares]=useState<WorkspaceShare[]>([])
 const [memberQuery,setMemberQuery]=useState(''),[memberSuggestions,setMemberSuggestions]=useState<string[]>([]),[access,setAccess]=useState<WorkspaceShare['access']>('editor')
 const selected=useMemo(()=>workspaces.find(workspace=>workspace.id===selectedID),[workspaces,selectedID])
 const refresh = useCallback(async () => {
   setLoadingWorkspaces(true)
   try {
     const result = await listWorkspaces()
     setWorkspaces(result)
     setLoadError(undefined)
     setSelectedID(current => result.some(item => item.id === current) ? current : result[0]?.id ?? '')
   } catch (error) {
     setLoadError(error instanceof Error ? error : new Error('读取工作区失败'))
   } finally {
     setLoadingWorkspaces(false)
   }
 }, [])
 useEffect(() => { void refresh() }, [refresh])
 useEffect(() => {
   let active = true
   setShares([])
   setShareError(undefined)
   if (!selected) return
   setLoadingShares(true)
   listWorkspaceShares(selected.id).then(result => {
     if (active) setShares(result)
   }).catch(error => {
     if (active) setShareError(error instanceof Error ? error : new Error('无法读取共享成员'))
   }).finally(() => {
     if (active) setLoadingShares(false)
   })
   return () => { active = false }
 }, [selected])
 useEffect(()=>{let active=true;const timer=setTimeout(()=>{if(!selected?.is_owner||memberQuery.trim().length<2){setMemberSuggestions([]);return}searchWorkspaceMembers(selected.id,memberQuery.trim()).then(result=>{if(active)setMemberSuggestions(result.map(item=>item.subject))}).catch(()=>{if(active)setMemberSuggestions([])})},180);return()=>{active=false;clearTimeout(timer)}},[selected,memberQuery])

 async function choose(){if(!bridge)return;setBusy(true);setMessage('');try{const value=await bridge.chooseWorkspace();if(value){setPath(value);setMessage('已选择本机目录。重新启动桌面服务后生效。')}}catch(error){setMessage(error instanceof Error?error.message:'选择目录失败')}finally{setBusy(false)}}
 async function openLocal(){if(!bridge||!path.trim())return;setBusy(true);setMessage('');try{await bridge.openWorkspace(path.trim());setMessage('本机工作区已设置。启动服务后可以创建任务。')}catch(error){setMessage(error instanceof Error?error.message:'打开目录失败')}finally{setBusy(false)}}
 async function addWorkspace(){if(!path.trim())return;setBusy(true);setMessage('');try{await createWorkspace(path.trim());setPath('');setMessage('工作区已登记。');await refresh()}catch(error){setMessage(error instanceof Error?error.message:'登记工作区失败')}finally{setBusy(false)}}
 async function grant(){if(!selected||!memberQuery.trim())return;setBusy(true);setMessage('');try{await putWorkspaceShare(selected.id,memberQuery.trim(),access);setMemberQuery('');setMemberSuggestions([]);setMessage('共享权限已保存。');setShares(await listWorkspaceShares(selected.id))}catch(error){setMessage(error instanceof Error?error.message:'保存共享权限失败')}finally{setBusy(false)}}
 async function changeShare(share:WorkspaceShare,next:WorkspaceShare['access']){if(!selected)return;setBusy(true);try{await putWorkspaceShare(selected.id,share.subject,next);setShares(await listWorkspaceShares(selected.id));setMessage('共享权限已更新。')}catch(error){setMessage(error instanceof Error?error.message:'更新共享权限失败')}finally{setBusy(false)}}
 async function revoke(share:WorkspaceShare){if(!selected)return;setBusy(true);try{await deleteWorkspaceShare(selected.id,share.subject);setShares(await listWorkspaceShares(selected.id));setMessage('已撤销共享。撤销会阻止后续请求，但不会终止已在执行中的任务。')}catch(error){setMessage(error instanceof Error?error.message:'撤销共享失败')}finally{setBusy(false)}}

 return <div className="operation-page">
   <header className="operation-band"><div><h1>工作区</h1><p>管理项目目录和共享成员，限定任务可以访问的文件范围。</p></div></header>
   <section className="operation-plane workspace-plane">
     <div className="stack">
       <div className="card form-stack">
         <h2><FolderPlus/>{bridge ? '本机工作区' : '登记服务器工作区'}</h2>
         {bridge ? <>
           <label>本机路径<input value={path} onChange={event => setPath(event.target.value)} placeholder="例如 C:\Projects\my-app"/></label>
           <p>更换前先停止桌面服务。任务执行仍受目录边界和人工审批保护。</p>
           <div className="button-row">
             <button className="secondary" onClick={choose} disabled={busy}>{busy ? '正在选择…' : '选择本机目录'}</button>
             <button onClick={openLocal} disabled={busy || !path.trim()}>使用本机目录</button>
           </div>
         </> : <>
           <div><label>Runner 相对路径<input value={path} onChange={event => setPath(event.target.value)} placeholder="例如 team-a/project"/></label>
             <p className="field-hint">请输入 Runner 主机 <code>/workspace</code> 下已有的目录。仅支持该目录内的相对路径。</p>
           </div>
           <button onClick={addWorkspace} disabled={busy || Boolean(loadError) || !path.trim()}><Plus/>{busy ? '正在登记…' : '添加工作区'}</button>
         </>}
         {message && <p role="status">{message}</p>}
       </div>
       <div className="card form-stack">
         <h2><FolderOpen/>可访问的工作区</h2>
         {loadingWorkspaces ? <p role="status">正在读取工作区…</p> : loadError ? <RequestIssue error={loadError}/> : workspaces.length === 0 ? <p className="empty-copy">还没有可访问的工作区。</p> :
           <ul className="workspace-list">{workspaces.map(workspace => <li key={workspace.id}>
             <button disabled={busy} onClick={() => {setSelectedID(workspace.id); setMemberQuery(''); setMemberSuggestions([]); setMessage('')}} aria-pressed={workspace.id === selectedID} aria-label={workspace.root}>
               <strong>{workspace.root}</strong>
               <span>{workspace.is_owner ? '所有者' : workspace.access === 'editor' ? '编辑者' : '查看者'}</span>
               {workspace.is_git && <span>{workspace.dirty ? 'Git 有未提交更改' : 'Git 工作区'}</span>}
             </button>
           </li>)}</ul>}
       </div>
     </div>
     <section className="card form-stack">
       <h2><Users/>共享成员</h2>
       {!selected ? <p className="empty-copy">选择工作区后查看成员和访问权限。</p> : <>
         <code>{selected.root}</code>
         {loadingShares ? <p role="status">正在读取成员…</p> : shareError ? <RequestIssue error={shareError}/> : shares.length === 0 ? <p className="empty-copy">当前没有共享成员。</p> :
           <ul className="resource-list">{shares.map(share => <li key={share.user_id}>
             <span>{share.subject}</span>
             {selected.is_owner ? <>
               <select aria-label={share.subject + ' 的访问权限'} disabled={busy} value={share.access}
                 onChange={event => void changeShare(share, event.target.value as WorkspaceShare['access'])}>
                 <option value="viewer">查看者</option><option value="editor">编辑者</option>
               </select>
               <button className="quiet-button danger" disabled={busy} onClick={() => void revoke(share)} aria-label={'撤销 ' + share.subject}>撤销</button>
             </> : <span>{share.access === 'editor' ? '编辑者' : '查看者'}</span>}
           </li>)}</ul>}
         {selected.is_owner && !shareError && <div className="form-stack share-controls">
           <label>成员账号<input value={memberQuery} onChange={event => setMemberQuery(event.target.value)} placeholder="输入至少两个字符搜索"/></label>
           {memberSuggestions.length > 0 && <ul aria-label="成员搜索结果">{memberSuggestions.map(subject => <li key={subject}>
             <button type="button" className="secondary" onClick={() => setMemberQuery(subject)} aria-label={'选择 ' + subject}>{subject}</button>
           </li>)}</ul>}
           <label>访问权限<select value={access} onChange={event => setAccess(event.target.value as WorkspaceShare['access'])}>
             <option value="editor">编辑者</option><option value="viewer">查看者</option>
           </select></label>
           <button disabled={busy || loadingShares || memberQuery.trim().length < 2} onClick={() => void grant()}>授予访问</button>
         </div>}
       </>}
     </section>
   </section>
 </div>
}
