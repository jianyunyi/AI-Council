'use client'

import {Fingerprint, ShieldCheck} from 'lucide-react'
import {useState} from 'react'

type Props = {
  hash: string
  version: number
  approved: boolean
  allowed: boolean
  busy: boolean
  onApprove: () => Promise<void>
}

export function ApprovalPanel({hash, version, approved, allowed, busy, onApprove}: Props) {
  const [confirmed, setConfirmed] = useState(false)
  const ready = Boolean(hash.trim()) && version > 0 && allowed && !busy
  return <section className="card form-stack approval-panel">
    <h2><Fingerprint/>人工批准执行</h2>
    <div><p>计划版本 v{version} · 审批哈希</p><code>{hash || '等待计划哈希'}</code></div>
    {!allowed ? <p role="alert">当前账号没有执行此操作所需的权限。</p> : <>
      <p>{approved ? '本计划已获批准。请核对当前版本后再执行。' : '批准前请检查变更文件、命令参数、目录、超时和恢复策略。'}</p>
      <label><input type="checkbox" checked={confirmed} disabled={!ready}
        onChange={event => setConfirmed(event.target.checked)}/>我确认这是本次要执行的不可变计划</label>
      <button disabled={!confirmed || !ready} onClick={() => {
        setConfirmed(false)
        void onApprove()
      }}><ShieldCheck/>{busy ? '正在提交…' : approved ? '执行已批准的计划' : '批准并执行'}</button>
    </>}
  </section>
}
