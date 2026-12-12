import type { RideMode, RideStatus } from '~/lib/contracts'

/** `ArrivalTolM` from docs/contracts/temporal.md#input. */
export const ARRIVAL_TOL_M = 100

export type RideAction = 'arrived' | 'start' | 'finish' | 'cancel'

export interface ActionAvailability {
  enabled: boolean
  /** Shown in `title` while the button is disabled. */
  reason?: string
}

export type ActionMap = Record<RideAction, ActionAvailability>

export interface ActionContext {
  mode: RideMode
  distanceToPickupM?: number
  distanceToDestM?: number
}

export const TERMINAL_STATUSES: RideStatus[] = [
  'COMPLETED',
  'CANCELLED',
  'NO_SHOW',
  'NO_DRIVER',
]

export function isTerminal(status: RideStatus): boolean {
  return TERMINAL_STATUSES.includes(status)
}

const ENABLED: ActionAvailability = { enabled: true }
function disabled(reason: string): ActionAvailability {
  return { enabled: false, reason }
}

function nearTarget(
  distanceM: number | undefined,
  target: 'pickup' | 'destination',
): ActionAvailability {
  if (distanceM === undefined) return disabled('Car position unavailable')
  if (distanceM > ARRIVAL_TOL_M) {
    return disabled(`Car ${Math.round(distanceM)} m from ${target}`)
  }
  return ENABLED
}

/**
 * Pure action matrix from the task. The single source of truth for ride state
 * is the store (events with `version`), never the HTTP response.
 */
export function validActions(status: RideStatus, ctx: ActionContext): ActionMap {
  if (isTerminal(status)) {
    return {
      arrived: disabled('Ride is finished'),
      start: disabled('Ride is finished'),
      finish: disabled('Ride is finished'),
      cancel: disabled('Ride is finished'),
    }
  }

  const cancel = ENABLED
  switch (status) {
    case 'REQUESTED':
    case 'MATCHING':
      return {
        arrived: disabled('No driver assigned yet'),
        start: disabled('Car has not arrived yet'),
        finish: disabled('Ride has not started'),
        cancel,
      }
    case 'ASSIGNED':
      return {
        arrived:
          ctx.mode === 'auto'
            ? disabled('In auto mode the Processor confirms arrival')
            : nearTarget(ctx.distanceToPickupM, 'pickup'),
        start: disabled('Car has not arrived yet'),
        finish: disabled('Ride has not started'),
        cancel,
      }
    case 'ARRIVED':
      return {
        arrived: disabled('Arrival already registered'),
        start: ENABLED,
        finish: disabled('Ride has not started'),
        cancel,
      }
    case 'IN_PROGRESS':
      return {
        arrived: disabled('Arrival already registered'),
        start: disabled('Ride already started'),
        finish:
          ctx.mode === 'auto'
            ? disabled('In auto mode the Processor confirms completion')
            : nearTarget(ctx.distanceToDestM, 'destination'),
        // The cancel validator only accepts REQUESTED..ARRIVED (temporal.md).
        cancel: disabled('Ride is already in progress'),
      }
    default:
      return {
        arrived: disabled('Ride is finished'),
        start: disabled('Ride is finished'),
        finish: disabled('Ride is finished'),
        cancel: disabled('Ride is finished'),
      }
  }
}