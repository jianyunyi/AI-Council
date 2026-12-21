'use client'
import {RequestIssue} from '@/components/request-issue'
import {Boxes, KeyRound, LockKeyhole, ShieldCheck, Trash2} from 'lucide-react'
import {useCallback,useEffect,useState} from 'react'
import {createProviderKey,deleteProviderKey,listProviderKeys,ProviderKeyProfile} from '@/lib/api'

export default function Providers(){
 const [provider, setProvider] = useState<ProviderKeyProfile['provider']>('openai')
 const [model, setModel] = useState('gpt-4o')
 const [baseUrl, setBaseUrl] = useState('')
 const [key, setKey] = useState('')
 const [profiles, setProfiles] = useState<ProviderKeyProfile[]>([])
 const [message, setMessage] = useState('')
 const [error, setError] = useState<Error>()
 const [loadError, setLoadError] = useState<Error>()
 const [busy, setBusy] = useState(false)
 const [loading, setLoading] = useState(true)
 const refresh = useCallback(async () => {
   try {
     setProfiles(await listProviderKeys())
     setLoadError(undefined)
   } catch (err) {
     setLoadError(err instanceof Error ? err : new Error('无法读取模型配置'))
   } finally {
     setLoading(false)
   }
 }, [])
 useEffect(() => { void refresh() }, [refresh])
 async function save() {
   if (busy || !key.trim() || !model.trim()) return
   setBusy(true)
   setError(undefined)
   setMessage('')
   try {
     await createProviderKey({provider, model: model.trim(), api_key: key,
       ...(provider === 'openai' && baseUrl.trim() ? {base_url: baseUrl.trim()} : {})})
     setKey('')
     setMessage('密钥已加密保存。新任务会使用此账号配置的模型。')
     await refresh()
   } catch (err) {
     setError(err instanceof Error ? err : new Error('保存失败'))
   } finally {
     setBusy(false)
   }
 }
 async function remove(id: string) {
   setBusy(true)
   setError(undefined)
   setMessage('')
   try {
     await deleteProviderKey(id)
     setProfiles(items => items.filter(item => item.id !== id))
     setMessage('密钥已删除。')
   } catch (err) {
     setError(err instanceof Error ? err : new Error('删除失败'))
   } finally {
     setBusy(false)
   }
 }
 return <div className="operation-page">
   <header className="operation-band">
     <div><h1>模型 Provider</h1><p>连接模型服务，管理当前账号用于协商的密钥。</p></div>
   </header>
   <section className="operation-plane">
     <form className="card form-stack" onSubmit={event => {event.preventDefault(); void save()}}>
       <h2><KeyRound/>添加模型</h2>
       <div className="field-pair">
         <label>厂商<select value={provider} onChange={event => {
           setProvider(event.target.value as ProviderKeyProfile['provider'])
           setModel('')
           setKey('')
           setBaseUrl('')
         }}>
           <option value="openai">OpenAI 兼容</option><option value="anthropic">Anthropic</option><option value="deepseek">DeepSeek</option>
         </select></label>
         <label>模型<input required value={model} onChange={event => setModel(event.target.value)} placeholder="输入模型 ID" autoComplete="off"/></label>
       </div>
       {provider === 'openai' && <div>
         <label>API Base URL（可选）<input value={baseUrl} onChange={event=>setBaseUrl(event.target.value)} placeholder="https://openrouter.ai/api/v1" autoComplete="url"/></label>
         <p className="field-hint">使用 OpenAI 兼容服务时，填写服务地址和对应的模型 ID。</p>
       </div>}
       <label>API Key<input required type="password" value={key} onChange={event => setKey(event.target.value)} autoComplete="new-password" placeholder="粘贴密钥"/></label>
       <p className="context-note"><ShieldCheck/>密钥在服务器端使用 AES-GCM 加密，仅关联当前账号。保存后只显示掩码。</p>
       {error && <RequestIssue error={error}/> }
       {message && <p role="status">{message}</p>}
       <button disabled={busy || Boolean(loadError) || !key.trim() || !model.trim()}><LockKeyhole/>{busy ? '正在保存…' : '加密保存 Key'}</button>
     </form>
     <div className="card form-stack">
       <h2><Boxes/>已配置模型</h2>
       {loading ? <p role="status">正在读取模型…</p> : loadError ? <RequestIssue error={loadError}/> : profiles.length === 0 ? <p className="empty-copy">还没有配置模型密钥。</p> :
         <ul className="resource-list">{profiles.map(profile => <li key={profile.id}>
           <div><strong>{profile.model}</strong><p>{profile.provider} · {profile.masked_key}</p>{profile.base_url && <p>{profile.base_url}</p>}</div>
           <button className="quiet-button danger" aria-label="删除" title="删除" disabled={busy} onClick={() => remove(profile.id)}><Trash2/></button>
         </li>)}</ul>}
     </div>
   </section>
 </div>
}
