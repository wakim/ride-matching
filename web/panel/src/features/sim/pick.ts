import type { LatLng } from '~/lib/contracts'
import { haversine, parseEntityId, RIO_BBOX } from '~/lib/geo'
import type { PanelStore } from '~/lib/store'

/** A car that is AVAILABLE, has a position and holds no ride or offer. */
export interface DriverPick {
  driverId: number
  position: LatLng
}

/** A passenger with a position and no active ride. */
export interface PassengerPick {
  id: number
  position: LatLng
}

const ACTIVE_RIDE_STATUSES = new Set([
  'REQUESTED',
  'MATCHING',
  'ASSIGNED',
  'ARRIVED',
  'IN_PROGRESS',
])

/** Moves a point by `meters` towards `bearingDeg` (0 = north, 90 = east). */
export function offsetPoint(point: LatLng, meters: number, bearingDeg = 0): LatLng {
  const radians = (bearingDeg * Math.PI) / 180
  const dLat = (meters * Math.cos(radians)) / 111_320
  const dLng =
    (meters * Math.sin(radians)) / (111_320 * Math.cos((point.lat * Math.PI) / 180))
  return { lat: point.lat + dLat, lng: point.lng + dLng }
}

/** True when the point is inside the Rio bounding box from config.md. */
export function insideRio(point: LatLng): boolean {
  const [minLng, minLat, maxLng, maxLat] = RIO_BBOX
  return (
    point.lng >= minLng && point.lng <= maxLng && point.lat >= minLat && point.lat <= maxLat
  )
}

/**
 * Cars that are AVAILABLE for matching: a position, no `driverStatus` entry
 * (the store only keeps non-AVAILABLE drivers), no active ride and no pending
 * offer.
 */
export function availableDrivers(state: PanelStore): DriverPick[] {
  const busyDrivers = new Set<number>()
  for (const ride of Object.values(state.rides)) {
    if (ride.driver_id !== undefined && ACTIVE_RIDE_STATUSES.has(ride.status)) {
      busyDrivers.add(ride.driver_id)
    }
  }
  for (const offer of Object.values(state.offers)) busyDrivers.add(offer.driver_id)

  const drivers: DriverPick[] = []
  for (const [entityId, item] of Object.entries(state.positions)) {
    let parsed: { kind: 'driver' | 'passenger'; num: number }
    try {
      parsed = parseEntityId(entityId)
    } catch {
      continue
    }
    if (parsed.kind !== 'driver') continue
    if (state.driverStatus[parsed.num] !== undefined) continue
    if (busyDrivers.has(parsed.num)) continue
    drivers.push({ driverId: parsed.num, position: { lat: item.lat, lng: item.lng } })
  }
  return drivers.sort((a, b) => a.driverId - b.driverId)
}

/**
 * An available car whose nearest available neighbour is farther than
 * `minNeighborM` (the first search radius, SEARCH_RADII_M = 1000): the only
 * car a request can reach in round 1.
 */
export function isolatedDriver(state: PanelStore, minNeighborM = 1000): DriverPick | null {
  const drivers = availableDrivers(state)
  for (const candidate of drivers) {
    let nearest = Number.POSITIVE_INFINITY
    for (const other of drivers) {
      if (other.driverId === candidate.driverId) continue
      nearest = Math.min(nearest, haversine(candidate.position, other.position))
      if (nearest <= minNeighborM) break
    }
    if (nearest > minNeighborM) return candidate
  }
  return null
}

/** Passengers with a position and no active ride. */
export function freePassengers(state: PanelStore): PassengerPick[] {
  const busyPassengers = new Set<number>()
  for (const ride of Object.values(state.rides)) {
    if (ACTIVE_RIDE_STATUSES.has(ride.status)) busyPassengers.add(ride.passenger_id)
  }
  const passengers: PassengerPick[] = []
  for (const [entityId, item] of Object.entries(state.positions)) {
    let parsed: { kind: 'driver' | 'passenger'; num: number }
    try {
      parsed = parseEntityId(entityId)
    } catch {
      continue
    }
    if (parsed.kind !== 'passenger' || busyPassengers.has(parsed.num)) continue
    passengers.push({ id: parsed.num, position: { lat: item.lat, lng: item.lng } })
  }
  return passengers.sort((a, b) => a.id - b.id)
}

/**
 * Destination ~`targetM` away from `from`: the free passenger closest to the
 * target distance, or an offset point when no passenger is in a useful range.
 */
export function pickDestination(
  state: PanelStore,
  from: LatLng,
  excludePassengerIds: number[] = [],
  targetM = 2000,
): LatLng {
  let best: { point: LatLng; delta: number } | null = null
  for (const passenger of freePassengers(state)) {
    if (excludePassengerIds.includes(passenger.id)) continue
    const distance = haversine(from, passenger.position)
    if (distance < 1000 || distance > 4000) continue
    const delta = Math.abs(distance - targetM)
    if (!best || delta < best.delta) best = { point: passenger.position, delta }
  }
  if (best) return best.point
  for (const bearing of [90, 45, 135, 0, 180, 270]) {
    const point = offsetPoint(from, targetM, bearing)
    if (insideRio(point)) return point
  }
  return offsetPoint(from, targetM, 90)
}
