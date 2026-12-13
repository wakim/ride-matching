import { createServerFn } from '@tanstack/react-start'
import type {
  FaultKind,
  FaultsResponse,
  LatLng,
  SimConfig,
  SimStats,
} from '~/lib/contracts'
import type { ApiResult } from '~/lib/result'
import { internalFetch } from '~/server/internal'
import { rideApi } from '~/server/rideapi'

/**
 * Server functions for the Simulator and Tests tabs (W03). They run on the
 * TanStack Start server: the browser never sees a dev token or the internal
 * service URLs. Every call returns a serializable ApiResult and never throws
 * for HTTP errors.
 */

function object(raw: unknown): Record<string, unknown> {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) throw new Error('invalid body')
  return raw as Record<string, unknown>
}

function text(value: unknown, name: string): string {
  if (typeof value !== 'string' || value.length === 0) throw new Error(`${name} is required`)
  return value
}

function number(value: unknown, name: string): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) {
    throw new Error(`${name} must be a finite number`)
  }
  return value
}

function integer(value: unknown, name: string, min: number, max?: number): number {
  if (
    typeof value !== 'number' ||
    !Number.isInteger(value) ||
    value < min ||
    (max !== undefined && value > max)
  ) {
    throw new Error(`${name} must be an integer between ${min} and ${max ?? 'infinity'}`)
  }
  return value
}

function latLng(value: unknown, name: string): LatLng {
  const point = value as Partial<LatLng> | null
  if (
    !point ||
    typeof point.lat !== 'number' ||
    typeof point.lng !== 'number' ||
    !Number.isFinite(point.lat) ||
    !Number.isFinite(point.lng)
  ) {
    throw new Error(`${name} must be a LatLng`)
  }
  return { lat: point.lat, lng: point.lng }
}

const SIM_KEYS = [
  'paused',
  'speed_kmh',
  'speed_mode',
  'speed_jitter',
  'stops',
  'gps_noise_m',
  'active_drivers',
  'active_passengers',
  'time_warp',
] as const
type SimKey = (typeof SIM_KEYS)[number]

/** Validates a partial SimConfig; unknown fields are rejected so typos never reach the simulator. */
function simConfigPatch(raw: unknown): Partial<SimConfig> {
  const body = object(raw)
  for (const key of Object.keys(body)) {
    if (!SIM_KEYS.includes(key as SimKey)) throw new Error(`unknown SimConfig field: ${key}`)
  }
  const patch: Partial<SimConfig> = {}
  if ('paused' in body) {
    if (typeof body.paused !== 'boolean') throw new Error('paused must be boolean')
    patch.paused = body.paused
  }
  if ('stops' in body) {
    if (typeof body.stops !== 'boolean') throw new Error('stops must be boolean')
    patch.stops = body.stops
  }
  if ('speed_mode' in body) {
    if (body.speed_mode !== 'fixed' && body.speed_mode !== 'osrm') {
      throw new Error('speed_mode must be fixed or osrm')
    }
    patch.speed_mode = body.speed_mode
  }
  if ('speed_kmh' in body) patch.speed_kmh = number(body.speed_kmh, 'speed_kmh')
  if ('speed_jitter' in body) patch.speed_jitter = number(body.speed_jitter, 'speed_jitter')
  if ('gps_noise_m' in body) patch.gps_noise_m = number(body.gps_noise_m, 'gps_noise_m')
  if ('active_drivers' in body) {
    patch.active_drivers = integer(body.active_drivers, 'active_drivers', 0)
  }
  if ('active_passengers' in body) {
    patch.active_passengers = integer(body.active_passengers, 'active_passengers', 0)
  }
  if ('time_warp' in body) patch.time_warp = integer(body.time_warp, 'time_warp', 1, 60)
  return patch
}

/** GET /v1/sim/config from the simulator. */
export const getSimConfig = createServerFn({ method: 'GET' }).handler(
  (): Promise<ApiResult<SimConfig>> => internalFetch<SimConfig>('simulator', '/v1/sim/config'),
)

/** PUT /v1/sim/config with only the changed fields; returns the complete stored SimConfig. */
export const putSimConfig = createServerFn({ method: 'POST' })
  .validator((raw: unknown): Partial<SimConfig> => simConfigPatch(raw))
  .handler(({ data }): Promise<ApiResult<SimConfig>> =>
    internalFetch<SimConfig>('simulator', '/v1/sim/config', {
      method: 'PUT',
      body: JSON.stringify(data),
    }),
  )

/**
 * GET /v1/sim/stats. Each call is served by one simulator pod (ClusterIP
 * balances); the panel aggregates by pod (CHANGES.md C24).
 */
export const getSimStats = createServerFn({ method: 'GET' }).handler(
  (): Promise<ApiResult<SimStats>> => internalFetch<SimStats>('simulator', '/v1/sim/stats'),
)

export interface PauseInput {
  seconds: number
}

/** POST /debug/pause on the worker admin: global pause of ReserveDriver (C05), 1–60 s. */
export const pauseWorker = createServerFn({ method: 'POST' })
  .validator((raw: unknown): PauseInput => {
    const body = object(raw)
    const seconds = body.seconds === undefined ? 35 : integer(body.seconds, 'seconds', 1, 60)
    return { seconds }
  })
  .handler(({ data }): Promise<ApiResult<void>> =>
    internalFetch<void>('worker', '/debug/pause', {
      method: 'POST',
      body: JSON.stringify({ seconds: data.seconds }),
    }),
  )

export interface ScenarioRequestInput {
  passenger_id: number
  pickup: LatLng
  dest: LatLng
  idempotencyKey: string
}

/** POST /v1/rides as ops, used by the scenarios (same contract as W02). */
export const scenarioRequestRide = createServerFn({ method: 'POST' })
  .validator((raw: unknown): ScenarioRequestInput => {
    const body = object(raw)
    return {
      passenger_id: integer(body.passenger_id, 'passenger_id', 1),
      pickup: latLng(body.pickup, 'pickup'),
      dest: latLng(body.dest, 'dest'),
      idempotencyKey: text(body.idempotencyKey, 'idempotencyKey'),
    }
  })
  .handler(({ data }): Promise<ApiResult<{ ride_id: string }>> =>
    rideApi<{ ride_id: string }>('/v1/rides', {
      method: 'POST',
      as: { role: 'ops' },
      headers: { 'Idempotency-Key': data.idempotencyKey },
      body: { passenger_id: data.passenger_id, pickup: data.pickup, dest: data.dest },
    }),
  )

export interface AcceptData {
  status: string
  ride_id?: string
}

/**
 * One accept call with the server clock around it: `sent_ms` is Date.now()
 * immediately before the Ride API call and `server_ms` immediately after the
 * response. The browser uses both to place the click relative to expires_at.
 */
export interface TimedAccept {
  sent_ms: number
  server_ms: number
  rtt_ms: number
  result: ApiResult<AcceptData>
}

async function acceptOnce(offerId: string, driverId: number): Promise<TimedAccept> {
  const sent = Date.now()
  const result = await rideApi<AcceptData>(
    `/v1/offers/${encodeURIComponent(offerId)}/accept`,
    { method: 'POST', as: { role: 'driver', id: driverId } },
  )
  const server = Date.now()
  return { sent_ms: sent, server_ms: server, rtt_ms: server - sent, result }
}

export interface AcceptInput {
  offerId: string
  driverId: number
}

function acceptInput(raw: unknown): AcceptInput {
  const body = object(raw)
  return {
    offerId: text(body.offerId, 'offerId'),
    driverId: integer(body.driverId, 'driverId', 1),
  }
}

/** POST /v1/offers/{id}/accept with the offer driver's dev token, returning the measured server timing. */
export const scenarioAccept = createServerFn({ method: 'POST' })
  .validator(acceptInput)
  .handler(({ data }): Promise<TimedAccept> => acceptOnce(data.offerId, data.driverId))

/**
 * Two accepts fired together on the server (Promise.all): browser→server
 * latency cannot serialize them.
 */
export const scenarioAcceptTwice = createServerFn({ method: 'POST' })
  .validator(acceptInput)
  .handler(async ({ data }): Promise<{ calls: TimedAccept[] }> => ({
    calls: await Promise.all([
      acceptOnce(data.offerId, data.driverId),
      acceptOnce(data.offerId, data.driverId),
    ]),
  }))

export interface CancelInput {
  rideId: string
}

/** POST /v1/rides/{id}/cancel as ops, used by the scenario cleanup. */
export const scenarioCancel = createServerFn({ method: 'POST' })
  .validator((raw: unknown): CancelInput => ({ rideId: text(object(raw).rideId, 'rideId') }))
  .handler(({ data }): Promise<ApiResult<{ status: string }>> =>
    rideApi<{ status: string }>(`/v1/rides/${encodeURIComponent(data.rideId)}/cancel`, {
      method: 'POST',
      as: { role: 'ops' },
      body: { reason: 'cenario de teste' },
    }),
  )

const FAULT_KINDS: FaultKind[] = ['pg_latency', 'valkey_latency', 'kafka_pause', 'http_error']

function faultKind(value: unknown): FaultKind {
  if (typeof value !== 'string' || !FAULT_KINDS.includes(value as FaultKind)) {
    throw new Error('unknown fault kind')
  }
  return value as FaultKind
}

/** GET /v1/dev/faults as ops: the active entries of the Ride API pod. */
export const getFaults = createServerFn({ method: 'GET' }).handler(
  (): Promise<ApiResult<FaultsResponse>> =>
    rideApi<FaultsResponse>('/v1/dev/faults', { as: { role: 'ops' } }),
)

export interface FaultInput {
  kind: FaultKind
  value_ms: number
  probability: number
  ttl_s: number
}

/** POST /v1/dev/faults as ops; returns the active list after the change. */
export const setFault = createServerFn({ method: 'POST' })
  .validator((raw: unknown): FaultInput => {
    const body = object(raw)
    return {
      kind: faultKind(body.kind),
      value_ms: integer(body.value_ms, 'value_ms', 0),
      probability: number(body.probability, 'probability'),
      ttl_s: integer(body.ttl_s, 'ttl_s', 1, 3600),
    }
  })
  .handler(({ data }): Promise<ApiResult<FaultsResponse>> =>
    rideApi<FaultsResponse>('/v1/dev/faults', {
      method: 'POST',
      as: { role: 'ops' },
      body: data,
    }),
  )

export interface ClearFaultsInput {
  kind?: FaultKind
}

/** DELETE /v1/dev/faults as ops: one kind, or all when kind is omitted. */
export const clearFaults = createServerFn({ method: 'POST' })
  .validator((raw: unknown): ClearFaultsInput => {
    const body = object(raw)
    return body.kind === undefined ? {} : { kind: faultKind(body.kind) }
  })
  .handler(({ data }): Promise<ApiResult<FaultsResponse>> => {
    const query = data.kind ? `?kind=${encodeURIComponent(data.kind)}` : ''
    return rideApi<FaultsResponse>(`/v1/dev/faults${query}`, {
      method: 'DELETE',
      as: { role: 'ops' },
    })
  })
