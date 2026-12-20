import './globals.css'
import {AppShell} from '@/components/app-shell'

export const metadata = {
  title: 'AI Council · 多模型协商工作台',
  description: '让多个模型独立提案、匿名互审，人工确认执行计划后，在指定工作区执行和验证。',
}

export default function Layout({ children }: { children: React.ReactNode }) {
  return <html lang="zh-CN"><body className="app-shell"><AppShell>{children}</AppShell></body></html>
}
