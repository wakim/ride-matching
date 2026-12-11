import { describe, expect, it, vi } from 'vitest'
import type { Envelope, Snapshot } from './contracts'
import type { ApiResult } from './result'
import { RIO_BBOX } from './geo'
import {
  GatewayClient,
  type ConnectionStatus,
  type GatewayClientOptions,
  type WebSocketLike,
} from './ws-client'

class FakeWebSocket implements WebSocketLike {
  static instances: FakeWebSocket[] = []
  readyState = 0
  onopen: (() => void) | null = null
  onmessage: ((event: { data: unknown }) => void) | null = null
  onclose: (() => void) | null = null
  onerror: (() => void) | null = null
  sent: string[] = []

  constructor(public url: string) {
    FakeWebSocket.instances.push(this)
  }

  open() {
    this.readyState = 1
    this.onopen?.()
  }

  receive(message: unknown) {
    this.onmessage?.({ data: JSON.stringify(message) })
  }

  fail() {
    this.readyState = 3
    this.onclose?.()
  }

  close() {
    this.readyState = 3
    this.onclose?.()
  }

  send(data: string) {
    this.sent.push(data)
  }
}

function timerHarness() {
  let current = 0
  let nextId = 1
  const timers = new Map<number, { at: number; fn: () => void }>()
  return {
    now: () => current,
    setTimeout: (fn: () => void, ms: number) => {
      const id = nextId++
      timers.set(id, { at: current + ms, fn })
      return id
    },
    clearTimeout: (id: unknown) => {
      timers.delete(id as number)
    },
    advance: (ms: number) => {
      current += ms
      for (const [id, timer] of [...timers]) {
        if (timer.at <= current) {
          timers.delete(id)
          timer.fn()
        }
      }
    },
    pendingDelays: () => [...timers.values()].map((timer) => timer.at - current),
  }
}

const snapshot: Snapshot = { as_of_ms: 1000, rides: [], offers: [], drivers: [] }

function message(id: string): Envelope {
  return {
    event_id: id,
    type: 'RideModeChanged',
    ride_id: 'r1',
    version: 2,
    occurred_at: '2026-12-10T21:00:00.000Z',
    payload: { mode: 'manual' },
  }
}

function makeClient(overrides: Partial<GatewayClientOptions> = {}) {
  FakeWebSocket.instances = []
  const timers = timerHarness()
  const order: string[] = []
  const fetchSnapshot = vi.fn(async (): Promise<ApiResult<Snapshot>> => ({
    ok: true, status: 200, data: snapshot,
  }))
  const client = new GatewayClient({
    url: 'ws://test/ws',
    getViewport: () => RIO_BBOX,
    fetchSnapshot,
    onHello: (hello) => order.push(`hello:${hello.pod}`),
    onPositions: (positions) => order.push(`positions:${positions.items.length}`),
    onSnapshot: (_snap, buffered) => order.push(`snapshot:${buffered.length}`),
    onEvent: (event) => order.push(`event:${event.event_id}`),
    onStatus: (status: ConnectionStatus) => order.push(`status:${status}`),
    WebSocketImpl: FakeWebSocket,
    now: timers.now,
    setTimeout: timers.setTimeout,
    clearTimeout: timers.clearTimeout,
    random: () => 0.5,
    ...overrides,
  })
  return { client, timers, order, fetchSnapshot }
}

async function flush() {
  for (let i = 0; i < 5; i += 1) await Promise.resolve()
}

describe('GatewayClient', () => {
  it('opens, sends viewport, fetches the snapshot and only then forwards events', async () => {
    const { client, order, fetchSnapshot } = makeClient()
    client.connect()
    expect(order).toEqual(['status:connecting'])

    const ws = FakeWebSocket.instances[0]
    ws.open()
    expect(JSON.parse(ws.sent[0])).toEqual({ t: 'viewport', bbox: RIO_BBOX })
    expect(order).toContain('status:syncing')

    ws.receive({ t: 'ride_event', event: message('buffered') })
    ws.receive({ t: 'positions', ts_ms: 1, items: [{ id: 'driver:1' }], removed: [], full: true })
    ws.receive({ t: 'hello', pod: 'gateway-0', server_time_ms: 1000 })
    await flush()

    expect(order).toContain('snapshot:1')
    expect(order).toContain('positions:1')
    expect(order).toContain('hello:gateway-0')
    expect(order.filter((entry) => entry.startsWith('event:'))).toEqual([])
    expect(order.indexOf('status:syncing')).toBeLessThan(order.indexOf('snapshot:1'))
    expect(order.indexOf('snapshot:1')).toBeLessThan(order.indexOf('status:live'))
    expect(fetchSnapshot).toHaveBeenCalledTimes(1)

    ws.receive({ t: 'ride_event', event: message('live') })
    expect(order).toContain('event:live')
    client.close()
  })

  it('reconnects with backoff and redoes the whole sequence', async () => {
    const { client, timers, order, fetchSnapshot } = makeClient()
    client.connect()
    const first = FakeWebSocket.instances[0]
    first.open()
    await flush()
    expect(order.filter((entry) => entry === 'status:live')).toHaveLength(1)

    first.fail()
    expect(order).toContain('status:offline')
    expect(timers.pendingDelays()).toContain(500)
    timers.advance(500)

    const second = FakeWebSocket.instances[1]
    expect(second).toBeDefined()
    expect(order.filter((entry) => entry === 'status:connecting')).toHaveLength(2)
    second.open()
    expect(JSON.parse(second.sent[0])).toEqual({ t: 'viewport', bbox: RIO_BBOX })
    await flush()
    expect(order.filter((entry) => entry === 'status:live')).toHaveLength(2)
    expect(fetchSnapshot).toHaveBeenCalledTimes(2)
    client.close()
  })

  it('pings every 15 s and reconnects after 35 s without any server message', async () => {
    const { client, timers, order } = makeClient()
    client.connect()
    const ws = FakeWebSocket.instances[0]
    ws.open()
    await flush()

    timers.advance(15_000)
    expect(ws.sent.map((raw) => JSON.parse(raw).t)).toContain('ping')
    expect(ws.readyState).toBe(1)

    timers.advance(20_000)
    expect(ws.readyState).toBe(3)
    expect(order).toContain('status:offline')
    timers.advance(500)
    expect(FakeWebSocket.instances).toHaveLength(2)
    client.close()
  })

  it('retries the snapshot with 1 s / 2 s backoff while keeping the buffer', async () => {
    const snapshotMock = vi.fn(
      async (): Promise<ApiResult<Snapshot>> => ({ ok: true, status: 200, data: snapshot }),
    )
    snapshotMock.mockRejectedValueOnce(new Error('network'))
    const { client, timers, order } = makeClient({ fetchSnapshot: snapshotMock })
    client.connect()
    const ws = FakeWebSocket.instances[0]
    ws.open()
    ws.receive({ t: 'ride_event', event: message('kept') })
    await flush()
    await vi.waitFor(() => expect(timers.pendingDelays()).toContain(1000))

    timers.advance(1000)
    await flush()
    expect(order).toContain('status:live')
    expect(order).toContain('snapshot:1')
    expect(snapshotMock).toHaveBeenCalledTimes(2)
    client.close()
  })
})