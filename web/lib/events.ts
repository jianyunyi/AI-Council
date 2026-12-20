import {apiBase, authorizationHeader} from './desktop'

export type CouncilEvent = {id: number; event: string; state?: string}

// The Go handler sends a finite SSE batch followed by a heartbeat and EOF.
// Fetch also permits the desktop session header without exposing it in the URL.
export function subscribe(taskId: string, onBatch: (events: CouncilEvent[]) => void, onConnection: (ok: boolean) => void) {
  const controller = new AbortController()
  let timer: ReturnType<typeof setTimeout>
  let last = 0
  async function read() {
    const url = apiBase() + '/tasks/' + encodeURIComponent(taskId) + '/events?after=' + last
    try {
      const response = await fetch(url, {
        headers: {accept: 'text/event-stream', ...authorizationHeader()},
        credentials: 'same-origin', cache: 'no-store', signal: controller.signal,
      })
      if (!response.ok || !response.headers.get('content-type')?.startsWith('text/event-stream')) {
        onConnection(false)
        if ([401, 403, 404].includes(response.status)) return
      } else {
        const body = await response.text()
        if (controller.signal.aborted) return
        const batch: CouncilEvent[] = []
        let cursor = last
        for (const block of body.split(/\r?\n\r?\n/)) {
          const id = Number(/^id: *(\d+)/m.exec(block)?.[1])
          const event = /^event: *([^\r\n]+)/m.exec(block)?.[1]
          const data = /^data: *([^\r\n]+)/m.exec(block)?.[1]
          if (!Number.isSafeInteger(id) || id <= cursor || !event || !data) continue
          const state = JSON.parse(data)?.state
          batch.push({id, event, state: typeof state === 'string' ? state : undefined})
          cursor = id
        }
        last = cursor
        onConnection(true)
        if (batch.length) onBatch(batch)
      }
    } catch {
      if (!controller.signal.aborted) onConnection(false)
    }
    if (!controller.signal.aborted) timer = setTimeout(read, 1500)
  }
  void read()
  return () => {
    clearTimeout(timer)
    controller.abort()
  }
}
