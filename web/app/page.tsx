'use client'

import Link from 'next/link'
import {useEffect, useState} from 'react'
import {ArrowRight, Download, FolderOpen, RefreshCw, ShieldCheck} from 'lucide-react'
import {CouncilTower} from '@/components/council-tower'
import {DesktopStatus, desktopBridge} from '@/lib/desktop-bridge'

function LocalService({bridge}: {bridge: NonNullable<ReturnType<typeof desktopBridge>>}) {
  const [status, setStatus] = useState<DesktopStatus>()
  const [message, setMessage] = useState('')
  const [destination, setDestination] = useState('')
  const [busy, setBusy] = useState(false)

  async function run(action: 'refresh' | 'toggle' | 'export') {
    setBusy(true)
    setMessage('')
    try {
      if (action === 'export') {
        const archive = await bridge.exportDiagnostics(destination)
        setMessage('诊断包已导出至 ' + archive)
      } else if (action === 'toggle' && status?.state === 'stopped') {
        setStatus(await bridge.start())
      } else {
        if (action === 'toggle') await bridge.stop()
        setStatus(await bridge.status())
      }
    } catch (error) {
      setMessage(error instanceof Error ? error.message : '服务操作失败')
    } finally {
      setBusy(false)
    }
  }
  useEffect(() => { void run('refresh') }, [])

  return <section className="service-panel card" aria-labelledby="service-title">
    <div><h2 id="service-title">本地服务控制</h2><p>{status?.state ?? '正在读取'} {status?.workspace}</p></div>
    {status?.last_error && <p role="alert">{status.last_error}</p>}
    <div className="button-row">
      <button onClick={() => run('toggle')} disabled={busy || !status}>{status?.state === 'stopped' ? '启动服务' : '安全停止服务'}</button>
      <button className="secondary" onClick={() => run('refresh')} disabled={busy}><RefreshCw/>刷新状态</button>
    </div>
    <label>诊断导出目录<input value={destination} onChange={event => setDestination(event.target.value)} placeholder="例如 C:\Users\you\Downloads"/></label>
    <button className="secondary" onClick={() => run('export')} disabled={busy || !destination.trim()}><Download/>导出脱敏诊断包</button>
    {message && <p role="status">{message}</p>}
  </section>
}

export default function Home() {
  const [bridge, setBridge] = useState<ReturnType<typeof desktopBridge>>()
  useEffect(() => setBridge(desktopBridge()), [])
  return <>
    <section className="tower-hero" aria-labelledby="home-title">
      <div className="tower-hero__command">
        <span className="eyebrow" lang="en">Multi-model council</span>
        <h1 id="home-title" aria-label="让多模型达成可执行共识">让多模型达成<br/><em>可执行共识</em></h1>
        <p>多个模型独立提案、匿名互审，由裁判整合为执行计划。你来决定是否执行。</p>
        <div className="hero-grid__actions">
          <Link href="/tasks/new">创建协商任务 <ArrowRight aria-hidden="true"/></Link>
          <Link href="/workspaces"><FolderOpen aria-hidden="true"/>选择工作区</Link>
        </div>
        <div className="approval-note"><ShieldCheck aria-hidden="true"/>所有变更均需人工批准</div>
      </div>
      <CouncilTower/>
    </section>
    {bridge && <LocalService bridge={bridge}/>}
  </>
}
