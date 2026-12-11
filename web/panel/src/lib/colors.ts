import type { DriverStatus, Phase, RideStatus } from './contracts'

const AVAILABLE = '#16a34a'
const OFFERED = '#f59e0b'
const PICKUP = '#2563eb'
const ON_TRIP = '#7c3aed'
const OFFLINE = '#6b7280'
const PASSENGER = '#0ea5e9'
const PASSENGER_REQUEST = '#ef4444'

/** Color of a car, from the statuses in the task's legend. */
export function driverColor(
  status: DriverStatus | undefined,
  phase: Phase | undefined,
  rideStatus: RideStatus | undefined,
): string {
  if (status === 'OFFLINE') return OFFLINE
  if (status === 'OFFERED') return OFFERED
  if (status === 'ON_TRIP') {
    if (phase === 'pickup' || rideStatus === 'ASSIGNED' || rideStatus === 'ARRIVED') return PICKUP
    if (phase === 'trip' || rideStatus === 'IN_PROGRESS') return ON_TRIP
    return PICKUP
  }
  return AVAILABLE
}

/** Color of a passenger: red while waiting, purple while riding. */
export function passengerColor(hasActiveRequest: boolean, onTrip: boolean): string {
  if (onTrip) return ON_TRIP
  return hasActiveRequest ? PASSENGER_REQUEST : PASSENGER
}

/** Passengers on a trip are drawn slightly smaller. */
export function passengerRadius(onTrip: boolean): number {
  return onTrip ? 3 : 4
}