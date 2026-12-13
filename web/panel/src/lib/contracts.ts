/** Types that mirror docs/contracts/{http-api,events,config}.md exactly (snake_case in JSON). */

export interface LatLng {
  lat: number
  lng: number
}

export type RideStatus =
  | 'REQUESTED'
  | 'MATCHING'
  | 'ASSIGNED'
  | 'ARRIVED'
  | 'IN_PROGRESS'
  | 'COMPLETED'
  | 'CANCELLED'
  | 'NO_SHOW'
  | 'NO_DRIVER'

export type DriverStatus = 'AVAILABLE' | 'OFFERED' | 'ON_TRIP' | 'OFFLINE'
export type RideMode = 'auto' | 'manual'
export type Phase = 'pickup' | 'trip'

/** Optional fields are omitted by the API when absent, never `null` (C12). */
export interface RideView {
  id: string
  passenger_id: number
  status: RideStatus
  mode: RideMode
  pickup: LatLng
  dest: LatLng
  version: number
  created_at: string
  updated_at: string
  driver_id?: number
  dist_m?: number
  dur_s?: number
  fare_cents?: number
}

export interface OfferView {
  /** `<ride_id>:<seq>` (C01). */
  id: string
  ride_id: string
  driver_id: number
  seq: number
  round: number
  expires_at: string
}

export interface Snapshot {
  as_of_ms: number
  rides: RideView[]
  offers: OfferView[]
  /** Only drivers whose status is not AVAILABLE. */
  drivers: Array<{ id: number; status: DriverStatus }>
}

interface EnvelopeBase {
  event_id: string
  ride_id: string
  version: number
  /** RFC 3339 UTC. */
  occurred_at: string
}

export interface RideCreatedPayload {
  passenger_id: number
  pickup: LatLng
  dest: LatLng
}
export interface DriverOfferedPayload {
  offer_id: string
  driver_id: number
  seq: number
  round: number
  expires_at: string
  distance_m: number
}
export interface OfferExpiredPayload {
  offer_id: string
  driver_id: number
}
export interface OfferRejectedPayload {
  offer_id: string
  driver_id: number
}
export interface DriverAssignedPayload {
  offer_id: string
  driver_id: number
  pickup: LatLng
  dest: LatLng
}
export interface DriverArrivedPayload {
  driver_id: number
  at: LatLng
}
export interface TripStartedPayload {
  driver_id: number
  passenger_id: number
  dest: LatLng
}
export interface TripCompletedPayload {
  driver_id: number
  dist_m: number
  dur_s: number
  fare_cents: number
}
export interface RideCancelledPayload {
  driver_id?: number
  reason: string
}
export interface RideModeChangedPayload {
  mode: RideMode
}
export interface PassengerNoShowPayload {
  driver_id: number
}
export interface NoDriverFoundPayload {
  rounds: number
}
export interface PaymentCapturedPayload {
  amount_cents: number
}

/** The 13 ride-events payloads from events.md, discriminated by `type`. */
export type Envelope =
  | (EnvelopeBase & { type: 'RideCreated'; payload: RideCreatedPayload })
  | (EnvelopeBase & { type: 'DriverOffered'; payload: DriverOfferedPayload })
  | (EnvelopeBase & { type: 'OfferExpired'; payload: OfferExpiredPayload })
  | (EnvelopeBase & { type: 'OfferRejected'; payload: OfferRejectedPayload })
  | (EnvelopeBase & { type: 'DriverAssigned'; payload: DriverAssignedPayload })
  | (EnvelopeBase & { type: 'DriverArrived'; payload: DriverArrivedPayload })
  | (EnvelopeBase & { type: 'TripStarted'; payload: TripStartedPayload })
  | (EnvelopeBase & { type: 'TripCompleted'; payload: TripCompletedPayload })
  | (EnvelopeBase & { type: 'RideCancelled'; payload: RideCancelledPayload })
  | (EnvelopeBase & { type: 'RideModeChanged'; payload: RideModeChangedPayload })
  | (EnvelopeBase & { type: 'PassengerNoShow'; payload: PassengerNoShowPayload })
  | (EnvelopeBase & { type: 'NoDriverFound'; payload: NoDriverFoundPayload })
  | (EnvelopeBase & { type: 'PaymentCaptured'; payload: PaymentCapturedPayload })

export type EventType = Envelope['type']

/** Gateway WebSocket messages. */
export interface Hello {
  t: 'hello'
  pod: string
  server_time_ms: number
}
export interface PositionItem {
  /** Full entity_id: `driver:42` or `passenger:7` (C21). */
  id: string
  lat: number
  lng: number
  heading: number
  speed_kmh: number
  ride_id?: string
  phase?: Phase
}
export interface Positions {
  t: 'positions'
  ts_ms: number
  items: PositionItem[]
  removed: string[]
  full: boolean
}
export interface RideEventMsg {
  t: 'ride_event'
  event: Envelope
}
export interface Pong {
  t: 'pong'
}
export type ServerMessage = Hello | Positions | RideEventMsg | Pong

/** `[minLng, minLat, maxLng, maxLat]`. */
export type BBox = [number, number, number, number]
export interface ViewportMsg {
  t: 'viewport'
  bbox: BBox
}
export interface PingMsg {
  t: 'ping'
}

export interface SimConfig {
  paused: boolean
  speed_kmh: number
  speed_mode: 'fixed' | 'osrm'
  speed_jitter: number
  stops: boolean
  gps_noise_m: number
  active_drivers: number
  active_passengers: number
  time_warp: number
}

export interface SimStats {
  pod: string
  drivers: number
  passengers: number
  on_trip: number
  ticks: number
  last_tick_ms: number
}

/** Fault kinds injectable through /v1/dev/faults (DEV_MODE only). */
export type FaultKind = 'pg_latency' | 'valkey_latency' | 'kafka_pause' | 'http_error'

/** One active fault; expires_at is RFC 3339 UTC. */
export interface FaultEntry {
  kind: FaultKind
  value_ms: number
  probability: number
  expires_at: string
}

export interface FaultsResponse {
  faults: FaultEntry[]
}