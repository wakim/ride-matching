import type {
  DriverStatus,
  Envelope,
  LatLng,
  OfferView,
  Phase,
  PositionItem,
  Positions,
  RideStatus,
  RideView,
  Snapshot,
} from './contracts'

const MAX_SEEN_EVENTS = 5000
const MAX_FINISHED = 30
const RIO_CENTER: LatLng = { lat: -22.9068, lng: -43.1729 }
const TERMINAL: RideStatus[] = ['COMPLETED', 'CANCELLED', 'NO_SHOW', 'NO_DRIVER']
const WAITING: RideStatus[] = ['REQUESTED', 'MATCHING', 'ASSIGNED', 'ARRIVED']

export interface RideState extends RideView {
  last_event_type?: string
  paid_cents?: number
  /** Created from a partial event; the store fetches `getRide` to complete it. */
  incomplete?: boolean
}

export type OfferState = OfferView & { seq?: number; distance_m?: number }

export interface PanelState {
  rides: Record<string, RideState>
  finished: RideState[]
  offers: Record<string, OfferState>
  /** Only non-AVAILABLE drivers, exactly as the snapshot reports them. */
  driverStatus: Record<number, DriverStatus>
  positions: Record<string, PositionItem>
  /** Simple LRU of event ids, capped at 5000. */
  seenEventIds: string[]
}

export function emptyPanelState(): PanelState {
  return {
    rides: {},
    finished: [],
    offers: {},
    driverStatus: {},
    positions: {},
    seenEventIds: [],
  }
}

function remember(state: PanelState, eventId: string): string[] {
  return [...state.seenEventIds, eventId].slice(-MAX_SEEN_EVENTS)
}

function patchRide(state: PanelState, id: string, patch: Partial<RideState>): PanelState {
  if (state.rides[id]) {
    return { ...state, rides: { ...state.rides, [id]: { ...state.rides[id], ...patch } } }
  }
  const index = state.finished.findIndex((ride) => ride.id === id)
  if (index < 0) return state
  const finished = [...state.finished]
  finished[index] = { ...finished[index], ...patch }
  return { ...state, finished }
}

function moveToFinished(state: PanelState, id: string): PanelState {
  const ride = state.rides[id]
  if (!ride) return state
  const rides = { ...state.rides }
  delete rides[id]
  return { ...state, rides, finished: [ride, ...state.finished].slice(0, MAX_FINISHED) }
}

function removeOffersOfRide(
  offers: Record<string, OfferState>,
  rideId: string,
): Record<string, OfferState> {
  return Object.fromEntries(Object.entries(offers).filter(([, offer]) => offer.ride_id !== rideId))
}

function deleteDriverStatus(
  state: PanelState,
  driverId: number,
  onlyIfOffered: boolean,
): PanelState {
  if (onlyIfOffered && state.driverStatus[driverId] !== 'OFFERED') return state
  if (!(driverId in state.driverStatus)) return state
  const driverStatus = { ...state.driverStatus }
  delete driverStatus[driverId]
  return { ...state, driverStatus }
}

function statusForEvent(env: Envelope): RideStatus {
  switch (env.type) {
    case 'RideCreated':
      return 'REQUESTED'
    case 'DriverOffered':
    case 'OfferExpired':
    case 'OfferRejected':
      return 'MATCHING'
    case 'DriverAssigned':
      return 'ASSIGNED'
    case 'DriverArrived':
      return 'ARRIVED'
    case 'TripStarted':
      return 'IN_PROGRESS'
    case 'TripCompleted':
      return 'COMPLETED'
    case 'RideCancelled':
      return 'CANCELLED'
    case 'PassengerNoShow':
      return 'NO_SHOW'
    case 'NoDriverFound':
      return 'NO_DRIVER'
    case 'RideModeChanged':
    case 'PaymentCaptured':
      return 'REQUESTED'
  }
}

/**
 * Creates a ride from an event received before the snapshot, using whatever
 * fields the payload carries. Missing fields are marked `incomplete` so the
 * store can call `getRide` outside this pure function.
 */
function ensureRide(state: PanelState, env: Envelope): PanelState {
  if (state.rides[env.ride_id] || state.finished.some((ride) => ride.id === env.ride_id)) {
    return state
  }

  let passengerId = 0
  let pickup: LatLng = RIO_CENTER
  let dest: LatLng = RIO_CENTER
  let driverId: number | undefined
  let complete = false

  switch (env.type) {
    case 'RideCreated':
      passengerId = env.payload.passenger_id
      pickup = env.payload.pickup
      dest = env.payload.dest
      complete = true
      break
    case 'DriverAssigned':
      pickup = env.payload.pickup
      dest = env.payload.dest
      driverId = env.payload.driver_id
      // Passenger id is not in this payload; the store completes it with `getRide`.
      complete = false
      break
    case 'TripStarted':
      passengerId = env.payload.passenger_id
      dest = env.payload.dest
      break
    case 'DriverArrived':
      driverId = env.payload.driver_id
      break
    case 'TripCompleted':
      driverId = env.payload.driver_id
      break
    case 'RideCancelled':
      driverId = env.payload.driver_id
      break
    case 'PassengerNoShow':
      driverId = env.payload.driver_id
      break
    case 'DriverOffered':
    case 'OfferExpired':
    case 'OfferRejected':
    case 'RideModeChanged':
    case 'NoDriverFound':
    case 'PaymentCaptured':
      break
  }

  const status = statusForEvent(env)
  const ride: RideState = {
    id: env.ride_id,
    passenger_id: passengerId,
    status,
    mode: 'auto',
    pickup,
    dest,
    version: env.version,
    created_at: env.occurred_at,
    updated_at: env.occurred_at,
    ...(driverId === undefined ? {} : { driver_id: driverId }),
    last_event_type: env.type,
    incomplete: !complete,
  }

  if (TERMINAL.includes(status)) {
    return { ...state, finished: [ride, ...state.finished].slice(0, MAX_FINISHED) }
  }
  return { ...state, rides: { ...state.rides, [env.ride_id]: ride } }
}

/** Merges a full `getRide` response into a ride created from a partial event. */
export function hydrateRide(state: PanelState, ride: RideView): PanelState {
  const existing =
    state.rides[ride.id] ?? state.finished.find((candidate) => candidate.id === ride.id)
  if (!existing) {
    return { ...state, rides: { ...state.rides, [ride.id]: { ...ride } } }
  }
  const incomplete = existing.incomplete === true
  const merged: RideState = {
    ...ride,
    ...existing,
    passenger_id: incomplete || existing.passenger_id === 0 ? ride.passenger_id : existing.passenger_id,
    pickup: incomplete ? ride.pickup : existing.pickup,
    dest: incomplete ? ride.dest : existing.dest,
    version: Math.max(existing.version, ride.version),
    created_at: incomplete ? ride.created_at : existing.created_at,
    updated_at: incomplete ? ride.updated_at : existing.updated_at,
    incomplete: false,
  }
  if (state.rides[ride.id]) {
    return { ...state, rides: { ...state.rides, [ride.id]: merged } }
  }
  const finished = state.finished.map((candidate) => (candidate.id === ride.id ? merged : candidate))
  return { ...state, finished }
}

/**
 * Applies one ride-event. Dedupes by `event_id`, discards stale versions,
 * then applies the effect from the reconciliation table in the task.
 */
export function applyEvent(state: PanelState, env: Envelope): PanelState {
  if (state.seenEventIds.includes(env.event_id)) return state
  let next: PanelState = { ...state, seenEventIds: remember(state, env.event_id) }

  const known =
    next.rides[env.ride_id] ?? next.finished.find((ride) => ride.id === env.ride_id)
  if (known && env.version <= known.version) return next

  next = ensureRide(next, env)
  const base: Partial<RideState> = {
    version: env.version,
    updated_at: env.occurred_at,
    last_event_type: env.type,
  }

  switch (env.type) {
    case 'RideCreated':
      next = patchRide(next, env.ride_id, {
        ...base,
        status: 'REQUESTED',
        passenger_id: env.payload.passenger_id,
        pickup: env.payload.pickup,
        dest: env.payload.dest,
        mode: 'auto',
        created_at: env.occurred_at,
        incomplete: false,
      })
      break

    case 'DriverOffered': {
      const payload = env.payload
      const offer: OfferState = {
        id: payload.offer_id,
        ride_id: env.ride_id,
        driver_id: payload.driver_id,
        seq: payload.seq,
        round: payload.round,
        expires_at: payload.expires_at,
        distance_m: payload.distance_m,
      }
      next = patchRide(next, env.ride_id, { ...base, status: 'MATCHING' })
      next = {
        ...next,
        offers: { ...next.offers, [offer.id]: offer },
        driverStatus: { ...next.driverStatus, [offer.driver_id]: 'OFFERED' },
      }
      break
    }

    case 'OfferExpired':
    case 'OfferRejected': {
      const offers = { ...next.offers }
      delete offers[env.payload.offer_id]
      next = patchRide(next, env.ride_id, base)
      next = { ...next, offers }
      next = deleteDriverStatus(next, env.payload.driver_id, true)
      break
    }

    case 'DriverAssigned': {
      const offers = { ...next.offers }
      delete offers[env.payload.offer_id]
      next = patchRide(next, env.ride_id, {
        ...base,
        status: 'ASSIGNED',
        driver_id: env.payload.driver_id,
        pickup: env.payload.pickup,
        dest: env.payload.dest,
      })
      next = {
        ...next,
        offers,
        driverStatus: { ...next.driverStatus, [env.payload.driver_id]: 'ON_TRIP' },
      }
      break
    }

    case 'DriverArrived':
      next = patchRide(next, env.ride_id, { ...base, status: 'ARRIVED' })
      break

    case 'TripStarted':
      next = patchRide(next, env.ride_id, {
        ...base,
        status: 'IN_PROGRESS',
        passenger_id: env.payload.passenger_id || next.rides[env.ride_id]?.passenger_id || 0,
        dest: env.payload.dest,
      })
      break

    case 'TripCompleted':
      next = patchRide(next, env.ride_id, {
        ...base,
        status: 'COMPLETED',
        dist_m: env.payload.dist_m,
        dur_s: env.payload.dur_s,
        fare_cents: env.payload.fare_cents,
      })
      next = deleteDriverStatus(next, env.payload.driver_id, false)
      next = moveToFinished(next, env.ride_id)
      break

    case 'RideCancelled':
      next = patchRide(next, env.ride_id, {
        ...base,
        status: 'CANCELLED',
        ...(env.payload.driver_id === undefined ? {} : { driver_id: env.payload.driver_id }),
      })
      next = { ...next, offers: removeOffersOfRide(next.offers, env.ride_id) }
      if (env.payload.driver_id !== undefined) {
        next = deleteDriverStatus(next, env.payload.driver_id, false)
      }
      next = moveToFinished(next, env.ride_id)
      break

    case 'PassengerNoShow':
      next = patchRide(next, env.ride_id, { ...base, status: 'NO_SHOW' })
      next = deleteDriverStatus(next, env.payload.driver_id, false)
      next = moveToFinished(next, env.ride_id)
      break

    case 'NoDriverFound':
      next = patchRide(next, env.ride_id, { ...base, status: 'NO_DRIVER' })
      next = { ...next, offers: removeOffersOfRide(next.offers, env.ride_id) }
      next = moveToFinished(next, env.ride_id)
      break

    case 'PaymentCaptured':
      next = patchRide(next, env.ride_id, { ...base, paid_cents: env.payload.amount_cents })
      break

    case 'RideModeChanged':
      next = patchRide(next, env.ride_id, { ...base, mode: env.payload.mode })
      break
  }

  return next
}

/**
 * Replaces rides/offers/driverStatus with the snapshot and reapplies buffered
 * events in arrival order. Positions and finished rides are kept.
 */
export function applySnapshot(
  state: PanelState,
  snapshot: Snapshot,
  buffered: Envelope[],
): PanelState {
  const rides: Record<string, RideState> = {}
  for (const ride of snapshot.rides) rides[ride.id] = { ...ride }
  const offers: Record<string, OfferState> = {}
  for (const offer of snapshot.offers) offers[offer.id] = { ...offer }
  const driverStatus: Record<number, DriverStatus> = {}
  for (const driver of snapshot.drivers) driverStatus[driver.id] = driver.status

  let next: PanelState = {
    ...state,
    rides,
    offers,
    driverStatus,
  }
  for (const env of buffered) next = applyEvent(next, env)
  return next
}

/** `full` replaces positions (viewport changed); otherwise positions are merged. Always honours `removed`. */
export function applyPositions(state: PanelState, message: Positions): PanelState {
  const positions: Record<string, PositionItem> = message.full
    ? {}
    : { ...state.positions }
  for (const item of message.items) positions[item.id] = item
  for (const id of message.removed) delete positions[id]
  return { ...state, positions }
}

/** True while a passenger is waiting for a car (for the map's red colour). */
export function isWaiting(status: RideStatus): boolean {
  return WAITING.includes(status)
}

/**
 * Phase of the assigned car implied by the ride status: it drives to the
 * passenger until the trip starts, then carries them to the destination.
 */
export function phaseForRide(status: RideStatus): Phase | undefined {
  if (status === 'ASSIGNED' || status === 'ARRIVED') return 'pickup'
  if (status === 'IN_PROGRESS') return 'trip'
  return undefined
}

/**
 * Active ride of a driver, used when a position arrives without ride_id/phase
 * (e.g. right after the simulator restarts). A driver has at most one active
 * ride; if the store is inconsistent, the most advanced status wins.
 */
export function activeRideForDriver(
  rides: Record<string, RideState>,
  driverId: number,
): { rideId: string; phase: Phase } | undefined {
  const byPriority: RideStatus[] = ['IN_PROGRESS', 'ARRIVED', 'ASSIGNED']
  for (const status of byPriority) {
    const ride = Object.values(rides).find(
      (candidate) => candidate.driver_id === driverId && candidate.status === status,
    )
    if (ride) return { rideId: ride.id, phase: phaseForRide(status) ?? 'pickup' }
  }
  return undefined
}