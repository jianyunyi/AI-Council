import Link from 'next/link'
import {getDesktopRuntime} from '@/lib/desktop'

export function RequestIssue({error}: {error: Error}) {
  const unauthorized = 'status' in error && error.status === 401
  if (unauthorized && !getDesktopRuntime()) {
    return <p role="alert">请先<Link href="/login">登录账户</Link>，再继续操作。</p>
  }
  return <p role="alert">{error.message}</p>
}
