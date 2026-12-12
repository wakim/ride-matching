import { serverNow } from '~/lib/clock'
import type { Envelope } from '~/lib/contracts'
import type { PanelStore } from '~/lib/store'
import { scenarioCancel } from '../server'
import { checkInvariants, type InvariantViolation } from '../invariants'
import { formatOffset, shortId } from '../format'

export { formatOffset, shortId }

/** Subset of the W01 zustand store the scenarios need (read + subscribe). */
export interface PanelStoreApi {
  getState(): PanelStore
  subscribe(listener: (state: PanelStore) => void): () => void
  subscribeEvents(handler: (event: Envelope) => void): () => void
}

export type LogLevel = 'info' | 'ok' | 'warn' | 'fail'
export type Verdict = 'pass' | 'fail' | 'inconclusive'

export interface StepLog {
  /** Milliseconds since the scenario started. */
  at: number
  level: LogLevel
  msg: string
  data?: unknown
}

export interface ScenarioCtx {
  store: PanelStoreApi
  waitForEvent(pred: (e: Envelope) => boolean, timeoutMs: number): Promise<Envelope>
  log(level: LogLevel, msg: string, data?: unknown): void
  /** "Stop" button. */
  signal: AbortSignal
  serverNow(): number
  /** Every accepted ride event since the run started (deduplicated by event_id). */
  events: Envelope[]
  /** Invariant violations observed at any point during the run (checker §5). */
  invariantViolations: InvariantViolation[]
  /** Accept-at-edge repeats (the card exposes the field, default 5). */
  iterations: number
}

export interface Scenario {
  id: string
  title: string
  description: string
  expected: string
  run(ctx: ScenarioCtx): Promise<Verdict>
}

/** Verdict plus the reasons, for the pure evaluators used by each scenario. */
export interface Evaluation {
  verdict: 'pass' | 'fail'
  reasons: string[]
}

export interface RunResult {
  verdict: Verdict
  reason?: string
  logs: StepLog[]
  events: Envelope[]
  startedAt: number
  endedAt: number
}

/** The user pressed "Stop". */
export class ScenarioAbort extends Error {}
/** A waitForEvent/waitFor deadline passed. */
export class ScenarioTimeout extends Error {}
/** The cluster state cannot run the scenario (no isolated car, no free passenger…). */
export class ScenarioPrecondition extends Error {}

/** Idempotency key with the `scenario-<id>-` prefix: easy to find in Postgres and Temporal. */
export function scenarioKey(id: string): string {
  return `scenario-${id}-${crypto.randomUUID()}`
}

/** Abortable sleep. */
export function sleep(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(new ScenarioAbort('stopped'))
      return
    }
    const timer = setTimeout(() => {
      cleanup()
      resolve()
    }, Math.max(0, ms))
    const onAbort = () => {
      cleanup()
      reject(new ScenarioAbort('stopped'))
    }
    const cleanup = () => {
      clearTimeout(timer)
      signal?.removeEventListener('abort', onAbort)
    }
    signal?.addEventListener('abort', onAbort, { once: true })
  })
}

/** Polls `check` every `intervalMs` until it returns a truthy value, times out or aborts. */
export async function waitFor<T>(
  check: () => T | undefined | null | false,
  timeoutMs: number,
  signal?: AbortSignal,
  intervalMs = 250,
): Promise<T> {
  const deadline = Date.now() + timeoutMs
  while (true) {
    const value = check()
    if (value) return value
    if (Date.now() >= deadline) throw new ScenarioTimeout(`timeout after ${timeoutMs} ms`)
    await sleep(intervalMs, signal)
  }
}

export interface OfferTimelineEntry {
  at: number
  type: 'DriverOffered' | 'OfferExpired' | 'OfferRejected' | 'DriverAssigned'
  offerId: string
  driverId: number
  rideId: string
}

/** DriverOffered/OfferExpired/OfferRejected/DriverAssigned for the given rides, in event time. */
export function offerTimeline(events: Envelope[], rideIds: string[]): OfferTimelineEntry[] {
  const wanted = new Set(rideIds)
  const timeline: OfferTimelineEntry[] = []
  for (const event of events) {
    if (!wanted.has(event.ride_id)) continue
    if (
      event.type === 'DriverOffered' ||
      event.type === 'OfferExpired' ||
      event.type === 'OfferRejected' ||
      event.type === 'DriverAssigned'
    ) {
      timeline.push({
        at: Date.parse(event.occurred_at),
        type: event.type,
        offerId: event.payload.offer_id,
        driverId: event.payload.driver_id,
        rideId: event.ride_id,
      })
    }
  }
  return timeline.sort((a, b) => a.at - b.at)
}

/** Highest number of simultaneous pending offers seen in a timeline. */
export function maxPendingOffers(
  timeline: OfferTimelineEntry[],
  driverId?: number,
): { max: number; at?: OfferTimelineEntry; offers: string[] } {
  const pending = new Set<string>()
  let max = 0
  let at: OfferTimelineEntry | undefined
  let offers: string[] = []
  for (const entry of timeline) {
    if (driverId !== undefined && entry.driverId !== driverId) continue
    if (entry.type === 'DriverOffered') {
      pending.add(entry.offerId)
      if (pending.size > max) {
        max = pending.size
        at = entry
        offers = [...pending]
      }
    } else {
      pending.delete(entry.offerId)
    }
  }
  return { max, at, offers }
}

/** Cancels rides still in REQUESTED/MATCHING/ASSIGNED/ARRIVED (mandatory cleanup). */
export async function cleanupRides(ctx: ScenarioCtx, rideIds: string[]): Promise<void> {
  const CANCELABLE = new Set(['REQUESTED', 'MATCHING', 'ASSIGNED', 'ARRIVED'])
  for (const rideId of new Set(rideIds)) {
    const state = ctx.store.getState()
    const ride = state.rides[rideId] ?? state.finished.find((candidate) => candidate.id === rideId)
    if (!ride || !CANCELABLE.has(ride.status)) continue
    ctx.log('info', `Cleanup: cancelling ride ${shortId(rideId)} (${ride.status})`)
    const result = await scenarioCancel({ data: { rideId } })
    ctx.log(
      result.ok ? 'ok' : 'warn',
      `Cleanup: cancel ${shortId(rideId)} → ${result.ok ? '200 CANCELLED' : `${result.status} ${result.error}`}`,
    )
  }
}

/** Reads a ride from the active map or the finished list. */
export function rideOutcome(store: PanelStoreApi, rideId: string): { rideId: string; status: string; driverId?: number } {
  const state = store.getState()
  const ride = state.rides[rideId] ?? state.finished.find((candidate) => candidate.id === rideId)
  return {
    rideId,
    status: ride?.status ?? 'UNKNOWN',
    ...(ride?.driver_id === undefined ? {} : { driverId: ride.driver_id }),
  }
}

const TERMINAL_OR_ASSIGNED = new Set([
  'ASSIGNED',
  'ARRIVED',
  'IN_PROGRESS',
  'COMPLETED',
  'CANCELLED',
  'NO_SHOW',
  'NO_DRIVER',
])

/** True when the ride reached ASSIGNED or a terminal status. */
export function rideSettled(store: PanelStoreApi, rideId: string): boolean {
  return TERMINAL_OR_ASSIGNED.has(rideOutcome(store, rideId).status)
}

export interface RunOptions {
  iterations?: number
  /** Streams each log line to the UI while the scenario runs. */
  onLog?: (entry: StepLog) => void
}

/**
 * Runs one scenario with a fresh event subscription, an invariant watcher and
 * cancellation. The scenario's own `finally` performs the cleanup; this
 * function only guarantees that its subscriptions are removed afterwards.
 */
export async function runScenario(
  scenario: Scenario,
  store: PanelStoreApi,
  signal: AbortSignal,
  options: RunOptions = {},
): Promise<RunResult> {
  const startedAt = Date.now()
  const logs: StepLog[] = []
  const events: Envelope[] = []
  const seen = new Set<string>()
  const waiters = new Set<(event: Envelope) => void>()
  const invariantViolations: InvariantViolation[] = []

  const log = (level: LogLevel, msg: string, data?: unknown): void => {
    const entry: StepLog = {
      at: Date.now() - startedAt,
      level,
      msg,
      ...(data === undefined ? {} : { data }),
    }
    logs.push(entry)
    options.onLog?.(entry)
  }

  const unsubscribeEvents = store.subscribeEvents((event) => {
    if (seen.has(event.event_id)) return
    seen.add(event.event_id)
    events.push(event)
    for (const waiter of [...waiters]) waiter(event)
  })

  const checkNow = (): void => {
    for (const violation of checkInvariants(store.getState())) {
      if (!invariantViolations.some((existing) => existing.key === violation.key)) {
        invariantViolations.push(violation)
      }
    }
  }
  const unsubscribeStore = store.subscribe(checkNow)
  checkNow()

  const waitForEvent = (
    pred: (e: Envelope) => boolean,
    timeoutMs: number,
  ): Promise<Envelope> => {
    const existing = events.find(pred)
    if (existing) return Promise.resolve(existing)
    return new Promise<Envelope>((resolve, reject) => {
      const waiter = (event: Envelope): void => {
        if (!pred(event)) return
        cleanup()
        resolve(event)
      }
      const timer = setTimeout(() => {
        cleanup()
        reject(new ScenarioTimeout(`no matching event after ${timeoutMs} ms`))
      }, timeoutMs)
      const onAbort = (): void => {
        cleanup()
        reject(new ScenarioAbort('stopped'))
      }
      const cleanup = (): void => {
        clearTimeout(timer)
        signal.removeEventListener('abort', onAbort)
        waiters.delete(waiter)
      }
      waiters.add(waiter)
      signal.addEventListener('abort', onAbort, { once: true })
      if (signal.aborted) onAbort()
    })
  }

  const ctx: ScenarioCtx = {
    store,
    waitForEvent,
    log,
    signal,
    serverNow,
    events,
    invariantViolations,
    iterations: Math.max(1, Math.min(10, options.iterations ?? 5)),
  }

  let verdict: Verdict = 'inconclusive'
  let reason: string | undefined
  try {
    log('info', `Running “${scenario.title}”`)
    verdict = await scenario.run(ctx)
  } catch (error) {
    if (error instanceof ScenarioAbort || signal.aborted) {
      verdict = 'inconclusive'
      reason = 'stopped'
      log('warn', 'Stopped by the user')
    } else if (error instanceof ScenarioPrecondition) {
      verdict = 'inconclusive'
      reason = 'precondition'
      log('warn', error.message)
    } else if (error instanceof ScenarioTimeout) {
      verdict = 'fail'
      reason = 'timeout'
      log('fail', `Timeout: ${error.message}`)
    } else {
      verdict = 'fail'
      reason = 'error'
      log('fail', error instanceof Error ? error.message : String(error))
    }
  } finally {
    unsubscribeEvents()
    unsubscribeStore()
    log(
      verdict === 'pass' ? 'ok' : verdict === 'fail' ? 'fail' : 'warn',
      `Verdict: ${verdict.toUpperCase()}`,
    )
  }

  return { verdict, ...(reason === undefined ? {} : { reason }), logs, events: [...events], startedAt, endedAt: Date.now() }
}
