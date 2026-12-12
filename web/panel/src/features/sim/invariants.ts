import type { PanelState } from '~/lib/reconcile'

/** Statuses in which a ride holds a driver. */
const TRIP_STATUSES = new Set(['ASSIGNED', 'ARRIVED', 'IN_PROGRESS'])

export type InvariantCode = 'I1' | 'I2' | 'I3'

export interface InvariantViolation {
  /** Stable identity of the violation (code + driver/ride), used to keep history. */
  key: string
  code: InvariantCode
  message: string
  driverId?: number
  rideIds?: string[]
}

function short(id: string): string {
  return id.length <= 10 ? id : `${id.slice(0, 8)}…`
}

/**
 * Invariants from the task, evaluated over the panel view:
 * I1 no driver in more than one ASSIGNED/ARRIVED/IN_PROGRESS ride;
 * I2 no driver with two pending offers;
 * I3 every ASSIGNED/ARRIVED/IN_PROGRESS ride has its driver ON_TRIP.
 */
export function checkInvariants(state: PanelState): InvariantViolation[] {
  const violations: InvariantViolation[] = []

  const ridesByDriver = new Map<number, string[]>()
  for (const ride of Object.values(state.rides)) {
    if (!TRIP_STATUSES.has(ride.status)) continue
    if (ride.driver_id === undefined) {
      violations.push({
        key: `I3:ride:${ride.id}`,
        code: 'I3',
        message: `Ride ${short(ride.id)} is ${ride.status} without a driver`,
        rideIds: [ride.id],
      })
      continue
    }
    const list = ridesByDriver.get(ride.driver_id) ?? []
    list.push(ride.id)
    ridesByDriver.set(ride.driver_id, list)
  }

  for (const [driverId, rideIds] of ridesByDriver) {
    if (rideIds.length > 1) {
      violations.push({
        key: `I1:driver:${driverId}`,
        code: 'I1',
        message: `Driver ${driverId} is in ${rideIds.length} active rides (${rideIds.map(short).join(', ')})`,
        driverId,
        rideIds,
      })
    }
    for (const rideId of rideIds) {
      const ride = state.rides[rideId]
      if (!ride || state.driverStatus[driverId] === 'ON_TRIP') continue
      violations.push({
        key: `I3:ride:${ride.id}`,
        code: 'I3',
        message: `Ride ${short(ride.id)} is ${ride.status} but driver ${driverId} is ${state.driverStatus[driverId] ?? 'AVAILABLE'}`,
        driverId,
        rideIds: [ride.id],
      })
    }
  }

  const offersByDriver = new Map<number, string[]>()
  for (const offer of Object.values(state.offers)) {
    const list = offersByDriver.get(offer.driver_id) ?? []
    list.push(offer.id)
    offersByDriver.set(offer.driver_id, list)
  }
  for (const [driverId, offerIds] of offersByDriver) {
    if (offerIds.length > 1) {
      violations.push({
        key: `I2:driver:${driverId}`,
        code: 'I2',
        message: `Driver ${driverId} has ${offerIds.length} pending offers (${offerIds.map(short).join(', ')})`,
        driverId,
      })
    }
  }

  return violations
}
