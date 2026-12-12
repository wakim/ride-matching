import { scenarioAcceptTwice, scenarioRequestRide, type TimedAccept } from '../server'
import {
  cleanupRides,
  scenarioKey,
  sleep,
  ScenarioPrecondition,
  shortId,
  type Evaluation,
  type Scenario,
} from './engine'
import { freePassengers, pickDestination } from '../pick'

export interface DoubleAcceptInput {
  calls: TimedAccept[]
  /** DriverAssigned events for the ride, deduplicated by event_id. */
  assignedEvents: number
}

interface FlatResult {
  ok: boolean
  status: number
  error: string
  body: string
}

function flatten(call: TimedAccept): FlatResult {
  return call.result.ok
    ? { ok: true, status: call.result.status, error: '', body: call.result.data.status }
    : {
        ok: false,
        status: call.result.status,
        error: call.result.error,
        body: '',
      }
}

function label(result: FlatResult): string {
  return result.ok ? '200 ' + result.body : result.status + ' ' + result.error
}

/**
 * Pure verdict: both 200 ASSIGNED (Temporal deduplicates the Update by
 * UpdateID = offer_id) OR exactly one 200 ASSIGNED and one 409
 * offer_not_current; never a 5xx; exactly one DriverAssigned event.
 */
export function evaluateDoubleAccept(input: DoubleAcceptInput): Evaluation {
  const reasons: string[] = []
  const results = input.calls.map(flatten)

  for (const result of results) {
    if (result.status >= 500) reasons.push('accept returned ' + label(result))
  }

  const assigned = results.filter((result) => result.ok && result.body === 'ASSIGNED')
  const bothAssigned = results.length === 2 && assigned.length === 2
  const notCurrent = results.filter(
    (result) => !result.ok && result.status === 409 && result.error === 'offer_not_current',
  )
  const oneAssignedOneNotCurrent = assigned.length === 1 && notCurrent.length === 1
  if (!bothAssigned && !oneAssignedOneNotCurrent) {
    reasons.push('unexpected accept results: ' + results.map(label).join(' / '))
  }
  if (results.some((result) => result.ok && result.body !== 'ASSIGNED')) {
    reasons.push('a 200 response had a status other than ASSIGNED')
  }
  if (input.assignedEvents !== 1) {
    reasons.push('expected exactly 1 DriverAssigned event, got ' + input.assignedEvents)
  }

  return { verdict: reasons.length === 0 ? 'pass' : 'fail', reasons }
}

export const doubleAccept: Scenario = {
  id: 'double-accept',
  title: 'Accept twice',
  description:
    'One offer is accepted twice at the same time. Both accepts are fired together on the server, so browser→server latency cannot serialize them. ' +
    'Temporal deduplicates the Update by UpdateID = offer_id.',
  expected:
    'Both calls 200 ASSIGNED, or one 200 ASSIGNED and the other 409 offer_not_current. Never a 5xx, and exactly one DriverAssigned event for the ride.',
  async run(ctx) {
    const initial = ctx.store.getState()
    const passenger = freePassengers(initial)[0]
    if (!passenger) throw new ScenarioPrecondition('No free passenger with a position.')
    const dest = pickDestination(initial, passenger.position, [passenger.id])

    let rideId: string | undefined
    try {
      const request = await scenarioRequestRide({
        data: {
          passenger_id: passenger.id,
          pickup: passenger.position,
          dest,
          idempotencyKey: scenarioKey('double-accept'),
        },
      })
      if (!request.ok) throw new Error('request failed: ' + request.status + ' ' + request.error)
      rideId = request.data.ride_id
      ctx.log('info', 'Ride ' + shortId(rideId) + ' requested; waiting for the first offer')

      const offer = await ctx.waitForEvent(
        (event) => event.type === 'DriverOffered' && event.ride_id === rideId,
        60_000,
      )
      if (offer.type !== 'DriverOffered') throw new Error('unreachable')
      ctx.log(
        'info',
        'Offer ' + shortId(offer.payload.offer_id) + ' for driver ' + offer.payload.driver_id + '; accepting twice',
      )

      const twice = await scenarioAcceptTwice({
        data: { offerId: offer.payload.offer_id, driverId: offer.payload.driver_id },
      })
      twice.calls.forEach((call, index) => {
        ctx.log(
          call.result.ok ? 'ok' : 'warn',
          'Accept #' + (index + 1) + ': ' + label(flatten(call)) + ' (rtt ' + call.rtt_ms + ' ms)',
        )
      })

      await sleep(3000, ctx.signal)
      const assignedEvents = ctx.events.filter(
        (event) => event.type === 'DriverAssigned' && event.ride_id === rideId,
      ).length
      const evaluation = evaluateDoubleAccept({ calls: twice.calls, assignedEvents })
      for (const reason of evaluation.reasons) ctx.log('fail', reason)
      ctx.log('info', 'DriverAssigned events for the ride: ' + assignedEvents)
      return evaluation.verdict
    } finally {
      if (rideId) await cleanupRides(ctx, [rideId])
    }
  },
}