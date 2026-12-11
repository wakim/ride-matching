import type { BBox, Envelope, Hello, Positions, ServerMessage, Snapshot } from './contracts'
import type { ApiResult } from './result'
import { clampBBox, RIO_BBOX } from './geo'

export type ConnectionStatus = 'connecting' | 'syncing' | 'live' | 'offline'

/** Structural WebSocket, so tests can inject a fake without a DOM. */
export interface WebSocketLike {
  readyState: number
  onopen: (() => void) | null
  onmessage: ((event: { data: unknown }) => void) | null
  onclose: (() => void) | null
  onerror: (() => void) | null
  send(data: string): void
  close(): void
}

export type WebSocketCtor = new (url: string) => WebSocketLike

export interface GatewayClientOptions {
  url: string
  getViewport: () => BBox
  fetchSnapshot: () => Promise<ApiResult<Snapshot>>
  onHello?: (hello: Hello) => void
  onPositions?: (message: Positions) => void
  /** Called with the snapshot and the ride-events buffered during `syncing`. */
  onSnapshot?: (snapshot: Snapshot, buffered: Envelope[]) => void
  onEvent?: (event: Envelope) => void
  onStatus?: (status: ConnectionStatus) => void
  WebSocketImpl?: WebSocketCtor
  now?: () => number
  setTimeout?: (fn: () => void, ms: number) => unknown
  clearTimeout?: (id: unknown) => void
  /** Injectable to make the jitter deterministic in tests. */
  random?: () => number
}

const CLOSED = 3
const PING_MS = 15_000
const STALE_MS = 35_000
const MAX_BUFFER = 5000
const SNAPSHOT_DELAYS = [1000, 2000, 4000]

/**
 * Gateway WebSocket client. Each (re)connection follows the contract order:
 * open → viewport → snapshot → apply snapshot → apply buffered events.
 * Positions are applied at any time; ride-events are buffered until `live`.
 */
export class GatewayClient {
  private readonly opts: GatewayClientOptions
  private ws: WebSocketLike | null = null
  private closed = false
  private syncing = false
  private live = false
  private buffer: Envelope[] = []
  private attempts = 0
  private liveSince = 0
  private lastMessageAt = 0
  private timers = new Set<unknown>()
  private pingTimer: unknown = null
  private watchdogTimer: unknown = null
  private reconnectTimer: unknown = null

  constructor(options: GatewayClientOptions) {
    this.opts = options
  }

  /** Opens the socket; no-op after an explicit `close()`. */
  connect(): void {
    if (this.closed) return
    this.clearAllTimers()
    this.reconnectTimer = null
    this.reportStatus('connecting')
    const Impl = this.opts.WebSocketImpl
    const socket = Impl
      ? new Impl(this.opts.url)
      : (new (globalThis.WebSocket as WebSocketCtor)(this.opts.url))
    this.ws = socket
    this.lastMessageAt = this.now()
    socket.onopen = () => this.handleOpen()
    socket.onmessage = (event) => this.handleMessage(event.data)
    socket.onclose = () => this.handleSocketGone()
    socket.onerror = () => this.handleSocketGone()
    this.schedulePing()
    this.scheduleWatchdog()
  }

  /** Sends the current viewport as `[minLng, minLat, maxLng, maxLat]`. */
  sendViewport(): void {
    const bbox = clampBBox(this.opts.getViewport())
    this.send({ t: 'viewport', bbox })
  }

  /** Stops reconnecting and closes the socket (call on unmount). */
  close(): void {
    this.closed = true
    const socket = this.dropSocket()
    this.clearAllTimers()
    try {
      socket?.close()
    } catch {
      // close() must never throw on unmount.
    }
    this.reportStatus('offline')
  }

  private now(): number {
    return this.opts.now?.() ?? Date.now()
  }

  private send(payload: unknown): void {
    if (!this.ws || this.ws.readyState === CLOSED) return
    this.ws.send(JSON.stringify(payload))
  }

  private setTimer(fn: () => void, ms: number): unknown {
    const id = this.opts.setTimeout
      ? this.opts.setTimeout(fn, ms)
      : setTimeout(fn, ms)
    this.timers.add(id)
    return id
  }

  private clearTimer(id: unknown): void {
    this.timers.delete(id)
    if (this.opts.clearTimeout) {
      this.opts.clearTimeout(id)
    } else {
      clearTimeout(id as ReturnType<typeof setTimeout>)
    }
  }

  private clearAllTimers(): void {
    for (const id of [...this.timers]) this.clearTimer(id)
    this.pingTimer = null
    this.watchdogTimer = null
  }

  private reportStatus(status: ConnectionStatus): void {
    if (typeof localStorage !== 'undefined' && localStorage.getItem('debug') === 'panel') {
      console.debug('[GatewayClient]', status)
    }
    this.opts.onStatus?.(status)
  }

  private handleOpen(): void {
    if (!this.ws || this.closed) return
    this.sendViewport()
    this.syncing = true
    this.live = false
    this.buffer = []
    this.lastMessageAt = this.now()
    this.scheduleWatchdog()
    this.reportStatus('syncing')
    void this.synchronize()
  }

  private async synchronize(): Promise<void> {
    let delayIndex = 0
    while (!this.closed && this.syncing && this.ws) {
      try {
        const result = await this.opts.fetchSnapshot()
        if (this.closed || !this.syncing || !this.ws) return
        if (result.ok) {
          this.opts.onSnapshot?.(result.data, this.buffer)
          this.buffer = []
          this.syncing = false
          this.live = true
          this.liveSince = this.now()
          this.attempts = 0
          this.reportStatus('live')
          return
        }
      } catch {
        // Network failures are treated like a failed snapshot: retry with backoff.
      }
      if (this.closed || !this.syncing || !this.ws) return
      await this.wait(SNAPSHOT_DELAYS[Math.min(delayIndex, SNAPSHOT_DELAYS.length - 1)])
      delayIndex += 1
    }
  }

  private wait(ms: number): Promise<void> {
    return new Promise((resolve) => {
      this.setTimer(resolve, ms)
    })
  }

  private handleMessage(data: unknown): void {
    let message: ServerMessage
    try {
      message = JSON.parse(typeof data === 'string' ? data : String(data)) as ServerMessage
    } catch {
      return
    }
    this.lastMessageAt = this.now()
    this.scheduleWatchdog()

    switch (message.t) {
      case 'hello':
        this.opts.onHello?.(message)
        break
      case 'positions':
        this.opts.onPositions?.(message)
        break
      case 'ride_event':
        if (this.syncing) {
          this.buffer.push(message.event)
          if (this.buffer.length > MAX_BUFFER) {
            this.buffer = []
            this.restart()
          }
        } else if (this.live) {
          this.opts.onEvent?.(message.event)
        }
        break
      case 'pong':
        break
    }
  }

  private schedulePing(): void {
    if (this.pingTimer !== null) this.clearTimer(this.pingTimer)
    this.pingTimer = this.setTimer(() => {
      if (this.closed) return
      if (this.ws && this.ws.readyState !== CLOSED) this.send({ t: 'ping' })
      this.schedulePing()
    }, PING_MS)
  }

  private scheduleWatchdog(): void {
    if (this.watchdogTimer !== null) this.clearTimer(this.watchdogTimer)
    this.watchdogTimer = this.setTimer(() => {
      if (this.closed) return
      if (this.now() - this.lastMessageAt >= STALE_MS) this.restart()
    }, STALE_MS)
  }

  private dropSocket(): WebSocketLike | null {
    const socket = this.ws
    this.ws = null
    return socket
  }

  /** Closes the current socket and schedules a fresh synchronization. */
  private restart(): void {
    const socket = this.dropSocket()
    this.syncing = false
    this.live = false
    try {
      socket?.close()
    } catch {
      // ignore
    }
    this.handleSocketGone()
  }

  private handleSocketGone(): void {
    if (this.closed || this.reconnectTimer !== null) return
    this.dropSocket()
    this.clearAllTimers()
    this.syncing = false
    this.live = false
    this.reportStatus('offline')

    if (this.liveSince > 0 && this.now() - this.liveSince >= 30_000) {
      this.attempts = 0
      this.liveSince = 0
    }
    const base = Math.min(10_000, 500 * 2 ** this.attempts)
    const jitter = 0.8 + 0.4 * (this.opts.random?.() ?? Math.random())
    const delay = Math.round(base * jitter)
    this.attempts += 1
    this.reconnectTimer = this.setTimer(() => {
      this.reconnectTimer = null
      this.connect()
    }, delay)
  }
}

/** Exposed for tests and callers that display the default Rio viewport. */
export const DEFAULT_VIEWPORT: BBox = RIO_BBOX