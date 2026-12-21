import {afterEach, expect, it, vi} from 'vitest'
import {subscribe} from './events'

function events(body: string) {
  return new Response(body, {headers:{'content-type':'text/event-stream'}})
}

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('resumes named batches at the last id, ignores duplicates and stops on unsubscribe', async () => {
  vi.useFakeTimers()
  const fetchMock = vi.spyOn(globalThis, 'fetch')
    .mockResolvedValueOnce(events('id: 1\nevent: task.created\ndata: {}\n\nid: 2\nevent: state.changed\ndata: {"state":"JUDGING"}\n\n: heartbeat\n\n'))
    .mockResolvedValueOnce(events('id: 2\r\nevent: state.changed\r\ndata: {}\r\n\r\nid: 3\r\nevent: approval.created\r\ndata: {}\r\n\r\n'))
  const receive = vi.fn()
  const stop = subscribe('a/b', receive, vi.fn())
  await vi.advanceTimersByTimeAsync(1500)
  expect(fetchMock.mock.calls.map(call => call[0])).toEqual(['/api/v1/tasks/a%2Fb/events?after=0','/api/v1/tasks/a%2Fb/events?after=2'])
  expect(receive.mock.calls[0][0][1]).toEqual({id:2,event:'state.changed',state:'JUDGING'})
  expect(receive.mock.calls[1][0]).toEqual([{id:3,event:'approval.created'}])
  stop()
  await vi.advanceTimersByTimeAsync(3000)
  expect(fetchMock).toHaveBeenCalledTimes(2)
})

it('uses the desktop runtime header and stops retrying after access is denied', async () => {
  vi.useFakeTimers()
  vi.stubGlobal('window', {__AI_COUNCIL_DESKTOP__: {apiBase:'http://127.0.0.1/api/v1',sessionToken:'test-only'}})
  const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response('', {status:403}))
  const connection = vi.fn()
  const stop = subscribe('t', vi.fn(), connection)
  await vi.advanceTimersByTimeAsync(3000)
  expect(fetchMock).toHaveBeenCalledTimes(1)
  expect(fetchMock).toHaveBeenCalledWith('http://127.0.0.1/api/v1/tasks/t/events?after=0',expect.objectContaining({headers:expect.objectContaining({authorization:'Bearer test-only'})}))
  expect(connection).toHaveBeenCalledWith(false)
  stop()
})
