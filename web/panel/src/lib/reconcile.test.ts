import { describe, expect, it } from 'vitest'
import type { Envelope, EventType, PositionItem, RideView, Snapshot } from './contracts'
import {
  applyEvent,
  applyPositions,
  applySnapshot,
  emptyPanelState,
  hydrateRide,
  type PanelState,
} from './reconcile'

let counter = 0
const lat = { lat: -22.97, lng: -43.18 }

function event(
  type: EventType,
  payload: unknown,
  overrides: Partial<Envelope> = {},
): Envelope {
  counter += 1
  return {
    event_id: `e${counter}`,
    type,
    ride_id: overrides.ride_id ?? 'r1',
    version: overrides.version ?? counter,
    occurred_at: `2026-12-10T21:00:${String(counter % 60).padStart(2, '0')}.000Z`,
    payload,
    ...overrides,
  } as Envelope
}

function ride(overrides: Partial<RideView> = {}): RideView {
  return {
    id: 'r1',
    passenger_id: 7,
    status: 'REQUESTED',
    mode: 'auto',
    pickup: lat,
    dest: lat,
    version: 1,
    created_at: '2026-12-10T21:00:00.000Z',
    updated_at: '2026-12-10T21:00:00.000Z',
    ...overrides,
  }
}

function withRide(version = 1): PanelState {
  return { ...emptyPanelState(), rides: { r1: { ...ride({ version }) } } }
}

function snapshot(rides: RideView[] = [ride()]): Snapshot {
  return { as_of_ms: 1000, rides, offers: [], drivers: [] }
}

describe('applySnapshot', () => {
  it('replaces rides and applies buffered events in order, discarding stale versions', () => {
    const stale = event('RideModeChanged', { mode: 'manual' }, { version: 3 })
    const fresh = event('RideModeChanged', { mode: 'manual' }, { version: 4 })
    const state = applySnapshot(
      withRide(3),
      snapshot([ride({ version: 3 })]),
      [stale, fresh],
    )
    expect(state.rides.r1.mode).toBe('manual')
    expect(state.rides.r1.version).toBe(4)
    expect(state.rides.r1.last_event_type).toBe('RideModeChanged')
  })

  it('keeps positions and finished rides, replacing only snapshot-managed collections', () => {
    const position: PositionItem = {
      id: 'driver:42', lat: -22.9, lng: -43.1, heading: 10, speed_kmh: 20,
    }
    const base: PanelState = {
      ...withRide(),
      positions: { 'driver:42': position },
      finished: [{ ...ride({ id: 'old' }) }],
    }
    const next = applySnapshot(base, { ...snapshot(), drivers: [{ id: 42, status: 'ON_TRIP' }] }, [])
    expect(next.positions['driver:42']).toEqual(position)
    expect(next.finished).toHaveLength(1)
    expect(next.driverStatus[42]).toBe('ON_TRIP')
  })
})

describe('applyEvent', () => {
  it('dedupes by event_id', () => {
    const created = event('RideCreated', {
      passenger_id: 7, pickup: lat, dest: lat,
    })
    const first = applyEvent(emptyPanelState(), created)
    const second = applyEvent(first, created)
    expect(second).toBe(first)
    expect(Object.keys(second.rides)).toEqual(['r1'])
  })

  it('RideCreated creates a REQUESTED ride with mode auto, pickup and dest', () => {
    const state = applyEvent(
      emptyPanelState(),
      event('RideCreated', { passenger_id: 7, pickup: lat, dest: lat }),
    )
    expect(state.rides.r1).toMatchObject({
      status: 'REQUESTED', passenger_id: 7, pickup: lat, dest: lat, mode: 'auto',
    })
  })

  it('DriverOffered sets MATCHING, creates the offer with seq/round/distance and marks the car OFFERED', () => {
    const state = applyEvent(
      withRide(),
      event('DriverOffered', {
        offer_id: 'r1:3', driver_id: 42, seq: 3, round: 2,
        expires_at: '2026-12-10T21:00:10.000Z', distance_m: 850.5,
      }, { version: 2 }),
    )
    expect(state.rides.r1.status).toBe('MATCHING')
    expect(state.offers['r1:3']).toMatchObject({
      id: 'r1:3', ride_id: 'r1', driver_id: 42, seq: 3, round: 2, distance_m: 850.5,
    })
    expect(state.driverStatus[42]).toBe('OFFERED')
  })

  it('OfferExpired and OfferRejected remove the offer and only release an OFFERED car', () => {
    const offered = applyEvent(
      withRide(),
      event('DriverOffered', {
        offer_id: 'r1:1', driver_id: 42, seq: 1, round: 1,
        expires_at: '2026-12-10T21:00:10.000Z', distance_m: 100,
      }, { version: 2 }),
    )
    const expired = applyEvent(
      offered,
      event('OfferExpired', { offer_id: 'r1:1', driver_id: 42 }, { version: 3 }),
    )
    expect(expired.offers['r1:1']).toBeUndefined()
    expect(expired.driverStatus[42]).toBeUndefined()

    const onTrip = applyEvent(
      { ...withRide(), driverStatus: { 42: 'ON_TRIP' } },
      event('OfferRejected', { offer_id: 'r1:1', driver_id: 42 }, { version: 2 }),
    )
    expect(onTrip.driverStatus[42]).toBe('ON_TRIP')
  })

  it('does not release a car that is already ON_TRIP for another ride', () => {
    const otherRide = { ...ride(), id: 'r2' }
    const state: PanelState = {
      ...emptyPanelState(),
      rides: { r1: { ...ride() }, r2: { ...otherRide } },
      driverStatus: { 42: 'ON_TRIP' },
      offers: {
        'r1:1': {
          id: 'r1:1', ride_id: 'r1', driver_id: 42, seq: 1, round: 1,
          expires_at: '2026-12-10T21:00:10.000Z',
        },
      },
    }
    const next = applyEvent(
      state,
      event('OfferExpired', { offer_id: 'r1:1', driver_id: 42 }, { version: 2 }),
    )
    expect(next.driverStatus[42]).toBe('ON_TRIP')
    expect(next.offers['r1:1']).toBeUndefined()
  })

  it('DriverAssigned sets ASSIGNED, removes the offer and marks the car ON_TRIP', () => {
    const offered = applyEvent(
      withRide(),
      event('DriverOffered', {
        offer_id: 'r1:1', driver_id: 42, seq: 1, round: 1,
        expires_at: '2026-12-10T21:00:10.000Z', distance_m: 100,
      }, { version: 2 }),
    )
    const next = applyEvent(
      offered,
      event('DriverAssigned', {
        offer_id: 'r1:1', driver_id: 42, pickup: lat, dest: lat,
      }, { version: 3 }),
    )
    expect(next.rides.r1).toMatchObject({ status: 'ASSIGNED', driver_id: 42 })
    expect(next.offers).toEqual({})
    expect(next.driverStatus[42]).toBe('ON_TRIP')
  })

  it('DriverArrived, TripStarted and RideModeChanged update status and mode', () => {
    let state = applyEvent(withRide(), event('DriverArrived', { driver_id: 42, at: lat }, { version: 2 }))
    expect(state.rides.r1.status).toBe('ARRIVED')
    state = applyEvent(
      state,
      event('TripStarted', { driver_id: 42, passenger_id: 7, dest: lat }, { version: 3 }),
    )
    expect(state.rides.r1.status).toBe('IN_PROGRESS')
    state = applyEvent(state, event('RideModeChanged', { mode: 'manual' }, { version: 4 }))
    expect(state.rides.r1.mode).toBe('manual')
  })

  it('TripCompleted moves the ride to finished, records fare/dist and releases the car', () => {
    const active = {
      ...withRide(2),
      driverStatus: { 42: 'ON_TRIP' as const },
    }
    const next = applyEvent(
      active,
      event('TripCompleted', {
        driver_id: 42, dist_m: 3200, dur_s: 420, fare_cents: 1613,
      }, { version: 3 }),
    )
    expect(next.rides.r1).toBeUndefined()
    expect(next.finished[0]).toMatchObject({
      status: 'COMPLETED', dist_m: 3200, fare_cents: 1613,
    })
    expect(next.driverStatus[42]).toBeUndefined()
  })

  it('RideCancelled moves to finished, removes offers and an optional driver', () => {
    const base = {
      ...withRide(2),
      driverStatus: { 42: 'OFFERED' as const },
      offers: {
        'r1:1': {
          id: 'r1:1', ride_id: 'r1', driver_id: 42, seq: 1, round: 1,
          expires_at: '2026-12-10T21:00:10.000Z',
        },
      },
    }
    const next = applyEvent(
      base,
      event('RideCancelled', { driver_id: 42, reason: 'user' }, { version: 3 }),
    )
    expect(next.finished[0].status).toBe('CANCELLED')
    expect(next.rides.r1).toBeUndefined()
    expect(next.offers).toEqual({})
    expect(next.driverStatus[42]).toBeUndefined()

    const noDriver = applyEvent(
      withRide(),
      event('RideCancelled', { reason: 'user' }, { version: 2 }),
    )
    expect(noDriver.finished[0].status).toBe('CANCELLED')
  })

  it('PassengerNoShow and NoDriverFound move the ride to finished', () => {
    const noShow = applyEvent(
      { ...withRide(), driverStatus: { 42: 'ON_TRIP' as const } },
      event('PassengerNoShow', { driver_id: 42 }, { version: 2 }),
    )
    expect(noShow.finished[0].status).toBe('NO_SHOW')
    expect(noShow.driverStatus[42]).toBeUndefined()

    const noDriver = applyEvent(
      withRide(),
      event('NoDriverFound', { rounds: 5 }, { version: 2 }),
    )
    expect(noDriver.finished[0].status).toBe('NO_DRIVER')
  })

  it('PaymentCaptured marks paid_cents on active and finished rides', () => {
    const active = applyEvent(
      withRide(),
      event('PaymentCaptured', { amount_cents: 1613 }, { version: 2 }),
    )
    expect(active.rides.r1.paid_cents).toBe(1613)

    const finishedState: PanelState = {
      ...emptyPanelState(),
      finished: [{ ...ride({ version: 2 }) }],
    }
    const finished = applyEvent(
      finishedState,
      event('PaymentCaptured', { amount_cents: 1613 }, { version: 3 }),
    )
    expect(finished.finished[0].paid_cents).toBe(1613)
  })

  it('discards a version lower than or equal to the known ride version', () => {
    const state = applyEvent(
      withRide(5),
      event('DriverArrived', { driver_id: 42, at: lat }, { version: 4 }),
    )
    expect(state.rides.r1.status).toBe('REQUESTED')
    expect(state.rides.r1.version).toBe(5)
  })

  it('creates a ride from an unknown event and hydrates missing fields', () => {
    const state = applyEvent(
      emptyPanelState(),
      event('DriverAssigned', {
        offer_id: 'unknown:1', driver_id: 42, pickup: lat, dest: lat,
      }, { ride_id: 'unknown', version: 3 }),
    )
    expect(state.rides.unknown).toMatchObject({ status: 'ASSIGNED', incomplete: true })
    const hydrated = hydrateRide(state, ride({ id: 'unknown', passenger_id: 7, version: 4 }))
    expect(hydrated.rides.unknown).toMatchObject({
      passenger_id: 7, incomplete: false, version: 4,
    })
  })

  it('accepts a RideView without optional driver_id, dist_m and fare_cents', () => {
    const minimal = ride()
    expect('driver_id' in minimal).toBe(false)
    expect('dist_m' in minimal).toBe(false)
    expect('fare_cents' in minimal).toBe(false)
    const state = applySnapshot(emptyPanelState(), snapshot([minimal]), [])
    expect(state.rides.r1).toEqual(minimal)
  })
})

describe('applyPositions', () => {
  const a: PositionItem = { id: 'driver:1', lat: -22.9, lng: -43.1, heading: 0, speed_kmh: 20 }
  const b: PositionItem = { id: 'passenger:2', lat: -22.91, lng: -43.11, heading: 0, speed_kmh: 0 }

  it('merges incremental positions', () => {
    const base = applyPositions(emptyPanelState(), {
      t: 'positions', ts_ms: 1, items: [a], removed: [], full: true,
    })
    const next = applyPositions(base, {
      t: 'positions', ts_ms: 2, items: [b], removed: [], full: false,
    })
    expect(Object.keys(next.positions)).toHaveLength(2)
  })

  it('replaces every position on full and always applies removed', () => {
    const base = applyPositions(emptyPanelState(), {
      t: 'positions', ts_ms: 1, items: [a, b], removed: [], full: true,
    })
    const next = applyPositions(base, {
      t: 'positions', ts_ms: 2, items: [a], removed: ['driver:1'], full: false,
    })
    expect(next.positions).toEqual({ 'passenger:2': b })

    const full = applyPositions(base, {
      t: 'positions', ts_ms: 3, items: [b], removed: [], full: true,
    })
    expect(full.positions).toEqual({ 'passenger:2': b })
  })
})