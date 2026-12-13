import { createServerFn } from '@tanstack/react-start'
import type { LatLng, RideMode } from '~/lib/contracts'
import { ok, type ApiResult } from '~/lib/result'
import { rideApi } from '~/server/rideapi'

export interface RequestRideInput {
  passenger_id: number
  pickup: LatLng
  dest: LatLng
  idempotencyKey: string
}
/** Successful reply of POST /v1/rides: 201 created, 200 deduplicated. */
export interface RequestRideResult {
  status: number
  ride_id: string
}
export interface OfferInput {
  offerId: string
  driverId: number
}
export interface RideInput {
  rideId: string
}
export interface CancelInput {
  rideId: string
  reason: string
}
export interface ModeInput {
  rideId: string
  mode: RideMode
}

function text(value: unknown, name: string): string {
  if (typeof value !== 'string' || value.length === 0) {
    throw new Error(`${name} is required`)
  }
  return value
}

function positiveInt(value: unknown, name: string): number {
  if (typeof value !== 'number' || !Number.isInteger(value) || value <= 0) {
    throw new Error(`${name} must be a positive integer`)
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

function rideMode(value: unknown): RideMode {
  if (value !== 'auto' && value !== 'manual') throw new Error('invalid mode')
  return value
}

function object(raw: unknown): Record<string, unknown> {
  if (!raw || typeof raw !== 'object') throw new Error('invalid body')
  return raw as Record<string, unknown>
}

/** Logs every action without ever logging a token. */
async function action<T>(
  name: string,
  field: 'ride_id' | 'offer_id',
  call: () => Promise<ApiResult<T>>,
  idOf: (result: ApiResult<T>) => string,
): Promise<ApiResult<T>> {
  const started = Date.now()
  const result = await call()
  console.log(
    JSON.stringify({
      level: 'info',
      msg: 'action',
      action: name,
      [field]: idOf(result),
      status: result.status,
      ...(result.ok ? {} : { error: result.error }),
      ms: Date.now() - started,
    }),
  )
  return result
}

export const requestRide = createServerFn({ method: 'POST' })
  .validator((raw: unknown): RequestRideInput => {
    const body = object(raw)
    return {
      passenger_id: positiveInt(body.passenger_id, 'passenger_id'),
      pickup: latLng(body.pickup, 'pickup'),
      dest: latLng(body.dest, 'dest'),
      idempotencyKey: text(body.idempotencyKey, 'idempotencyKey'),
    }
  })
  .handler(({ data }): Promise<ApiResult<RequestRideResult>> =>
    action(
      'requestRide',
      'ride_id',
      () =>
        rideApi<{ ride_id: string }>('/v1/rides', {
          method: 'POST',
          as: { role: 'ops' },
          headers: { 'Idempotency-Key': data.idempotencyKey },
          body: {
            passenger_id: data.passenger_id,
            pickup: data.pickup,
            dest: data.dest,
          },
        }).then((result) =>
          result.ok
            ? ok(result.status, { status: result.status, ride_id: result.data.ride_id })
            : result,
        ),
      (result) => (result.ok ? result.data.ride_id : ''),
    ),
  )

export const acceptOffer = createServerFn({ method: 'POST' })
  .validator((raw: unknown): OfferInput => {
    const body = object(raw)
    return {
      offerId: text(body.offerId, 'offerId'),
      driverId: positiveInt(body.driverId, 'driverId'),
    }
  })
  .handler(({ data }): Promise<ApiResult<{ status: string; ride_id: string }>> =>
    action(
      'acceptOffer',
      'offer_id',
      () =>
        rideApi<{ status: string; ride_id: string }>(
          `/v1/offers/${encodeURIComponent(data.offerId)}/accept`,
          { method: 'POST', as: { role: 'driver', id: data.driverId } },
        ),
      () => data.offerId,
    ),
  )

export const rejectOffer = createServerFn({ method: 'POST' })
  .validator((raw: unknown): OfferInput => {
    const body = object(raw)
    return {
      offerId: text(body.offerId, 'offerId'),
      driverId: positiveInt(body.driverId, 'driverId'),
    }
  })
  .handler(({ data }): Promise<ApiResult<{ status: string }>> =>
    action(
      'rejectOffer',
      'offer_id',
      () =>
        rideApi<{ status: string }>(
          `/v1/offers/${encodeURIComponent(data.offerId)}/reject`,
          { method: 'POST', as: { role: 'driver', id: data.driverId } },
        ),
      () => data.offerId,
    ),
  )

function simpleRideAction(route: string) {
  return (rideId: string) =>
    rideApi<{ status: string }>(`/v1/rides/${encodeURIComponent(rideId)}/${route}`, {
      method: 'POST',
      as: { role: 'ops' },
    })
}

// Declared at the top level on purpose: TanStack Start only turns a direct
// createServerFn call into an RPC stub. Inside a helper factory the handler is
// bundled into the client and runs in the browser, where the internal URLs and
// the dev token do not exist.
export const markArrived = createServerFn({ method: 'POST' })
  .validator((raw: unknown): RideInput => ({ rideId: text(object(raw).rideId, 'rideId') }))
  .handler(({ data }): Promise<ApiResult<{ status: string }>> =>
    action(
      'markArrived',
      'ride_id',
      () => simpleRideAction('arrived')(data.rideId),
      () => data.rideId,
    ),
  )

export const startRide = createServerFn({ method: 'POST' })
  .validator((raw: unknown): RideInput => ({ rideId: text(object(raw).rideId, 'rideId') }))
  .handler(({ data }): Promise<ApiResult<{ status: string }>> =>
    action(
      'startRide',
      'ride_id',
      () => simpleRideAction('start')(data.rideId),
      () => data.rideId,
    ),
  )

export const completeRide = createServerFn({ method: 'POST' })
  .validator((raw: unknown): RideInput => ({ rideId: text(object(raw).rideId, 'rideId') }))
  .handler(({ data }): Promise<ApiResult<{ status: string; fare_cents: number }>> =>
    action(
      'completeRide',
      'ride_id',
      () =>
        rideApi<{ status: string; fare_cents: number }>(
          `/v1/rides/${encodeURIComponent(data.rideId)}/complete`,
          { method: 'POST', as: { role: 'ops' } },
        ),
      () => data.rideId,
    ),
  )

export const cancelRide = createServerFn({ method: 'POST' })
  .validator((raw: unknown): CancelInput => {
    const body = object(raw)
    return {
      rideId: text(body.rideId, 'rideId'),
      reason: text(body.reason, 'reason'),
    }
  })
  .handler(({ data }): Promise<ApiResult<{ status: string }>> =>
    action(
      'cancelRide',
      'ride_id',
      () =>
        rideApi<{ status: string }>(
          `/v1/rides/${encodeURIComponent(data.rideId)}/cancel`,
          { method: 'POST', as: { role: 'ops' }, body: { reason: data.reason } },
        ),
      () => data.rideId,
    ),
  )

export const setRideMode = createServerFn({ method: 'POST' })
  .validator((raw: unknown): ModeInput => {
    const body = object(raw)
    return {
      rideId: text(body.rideId, 'rideId'),
      mode: rideMode(body.mode),
    }
  })
  .handler(({ data }): Promise<ApiResult<void>> =>
    action(
      'setRideMode',
      'ride_id',
      () =>
        rideApi<void>(`/v1/rides/${encodeURIComponent(data.rideId)}/mode`, {
          method: 'PUT',
          as: { role: 'ops' },
          body: { mode: data.mode },
        }),
      () => data.rideId,
    ),
  )