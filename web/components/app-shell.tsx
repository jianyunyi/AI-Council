'use client'

import Link from 'next/link'
import {usePathname} from 'next/navigation'
import {useRef} from 'react'
import {ArrowUpRight, BookOpen, Boxes, CircleUserRound, ClipboardList, FolderOpen, Layers3, LayoutGrid, Users, X} from 'lucide-react'
import {AuthProvider, useAuth} from './auth-session'

const pages = [
  {href: '/', label: '概览', icon: LayoutGrid},
  {href: '/tasks/new', label: '任务', icon: ClipboardList},
  {href: '/providers', label: '模型', icon: Boxes},
  {href: '/workspaces', label: '工作区', icon: FolderOpen},
]

function Guide() {
  const dialog = useRef<HTMLDialogElement>(null)
  return <>
    <button className="guide-trigger" aria-label="使用指南" title="使用指南" onClick={() => dialog.current?.showModal()}>
      <BookOpen size={19} aria-hidden="true" />
    </button>
    <dialog ref={dialog} aria-labelledby="guide-title" className="guide">
      <header><h2 id="guide-title">开始第一次协商</h2>
        <button className="quiet-button" aria-label="关闭指南" onClick={() => dialog.current?.close()}><X size={20}/></button>
      </header>
      <ol>
        <li><Link href="/providers" onClick={() => dialog.current?.close()}>配置模型 <ArrowUpRight/></Link><p>使用个人模型时，请添加密钥并确保有独立的模型参与互审。</p></li>
        <li><Link href="/workspaces" onClick={() => dialog.current?.close()}>登记工作区 <ArrowUpRight/></Link><p>选择有编辑权限的项目目录。桌面版可以直接选择本机目录。</p></li>
        <li><Link href="/tasks/new" onClick={() => dialog.current?.close()}>创建任务 <ArrowUpRight/></Link><p>写明需求，每行填写一条验收标准。模型完成评审后，请逐项检查变更和命令，再决定是否批准执行。</p></li>
      </ol>
    </dialog>
  </>
}

function Header() {
  const auth = useAuth()
  const path = usePathname()
  const canManage = auth.can('admin:users') || auth.can('admin:roles')
  const links = canManage ? [...pages, {href: '/admin/users', label: '用户管理', icon: Users}] : pages
  return <header className="app-shell__header">
    <div className="header-inner">
      <Link className="app-shell__brand" href="/" aria-label="AI Council 首页">
        <Layers3 size={32} strokeWidth={2.4} aria-hidden="true"/><strong>AI Council</strong>
      </Link>
      <nav aria-label="控制台索引">
        {links.map(({href, label, icon: Icon}) => {
          const active = href === '/tasks/new' ? path?.startsWith('/tasks/') : path === href
          return <Link key={href} href={href} aria-current={active ? 'page' : undefined}>
            <Icon size={17} aria-hidden="true"/>{label}
          </Link>
        })}
      </nav>
      <div className="header-tools">
        <Guide/>
        {auth.status === 'authenticated' ? <Link className="nav-account" href="/account" aria-current={path === '/account' ? 'page' : undefined}>
          <CircleUserRound size={18} aria-hidden="true"/><span>{auth.identity?.subject}</span>
        </Link> : auth.isDesktop ? <span className="nav-runtime">本地会话</span> :
          <Link className="nav-account" href="/login"><CircleUserRound size={18} aria-hidden="true"/>登录</Link>}
      </div>
    </div>
  </header>
}

export function AppShell({children}: {children: React.ReactNode}) {
  return <AuthProvider><Header/><main className="app-shell__main">{children}</main></AuthProvider>
}
