import type { Envelope } from '~/lib/contracts'
import { scenarioAccept, scenarioRequestRide } from '../server'
import {
  cleanupRides,
  maxPendingOffers,
  offerTimeline,
  rideOutcome,
  rideSettled,
  scenarioKey,
  sleep,
  waitFor,
  ScenarioPrecondition,
  type Evaluation,
  type OfferTimelineEntry,
  type Scenario,
} from './engine'
import { freePassengers, isolatedDriver, offsetPoint, pickDestination } from '../pick'

export interface TwoRequestsInput {
  driverId: number
  outcomes: Array<{ rideId: string; status: string; driverId?: number }>
  timeline: OfferTimelineEntry[]
  invariantViolations: number
}

/**
 * Pure verdict: exactly one ride got the isolated car, the other got another
 * car or NO_DRIVER, the car never had two pending offers and the invariant
 * checker stayed clean.
 */
export function evaluateTwoRequests(input: TwoRequestsInput): Evaluation {
  const reasons: string[] = []

  const assignedToCar = input.outcomes.filter(
    (outcome) => outcome.driverId === input.driverId && outcome.status !== 'NO_DRIVER',
  )
  if (assignedToCar.length !== 1) {
    reasons.push(
      'expected exactly one ride assigned to driver ' +
        input.driverId +
        ', got ' +
        assignedToCar.length,
    )
  }

  for (const outcome of input.outcomes) {
    if (outcome.driverId === input.driverId) continue
    const acceptable = outcome.status === 'NO_DRIVER' || outcome.driverId !== undefined
    if (!acceptable) {
      reasons.push(
        'ride ' +
          outcome.rideId.slice(0, 8) +
          '… ended as ' +
          outcome.status +
          ' without another driver or NO_DRIVER',
      )
    }
  }

  const pending = maxPendingOffers(input.timeline, input.driverId)
  if (pending.max > 1) {
    reasons.push(
      'driver ' +
        input.driverId +
        ' had ' +
        pending.max +
        ' simultaneous pending offers (' +
        pending.offers.map((id) => id.slice(0, 12)).join(', ') +
        ')',
    )
  }

  if (input.invariantViolations > 0) {
    reasons.push(input.invariantViolations + ' invariant violation(s) during the run')
  }

  return { verdict: reasons.length === 0 ? 'pass' : 'fail', reasons }
}

/** Logs one DriverOffered/expiry/assignment line for the timeline. */
function describeTimeline(timeline: OfferTimelineEntry[]): string {
  if (timeline.length === 0) return 'no offer events'
  return timeline
    .map(
      (entry) =>
        entry.type +
        '(' +
        entry.offerId.slice(-4) +
        ', d' +
        entry.driverId +
        ', ' +
        entry.rideId.slice(0, 6) +
        '…)',
    )
    .join(' → ')
}

export const twoRequests: Scenario = {
  id: 'two-requests',
  title: 'Two requests at the same point',
  description:
    'Two rides are requested 5 m apart, next to a single isolated car, and every offer for them is accepted automatically. ' +
    'The lock in Valkey is only an optimization: the fence in Postgres must let exactly one of them hold the car. ' +
    'Boarding happens next to the car, so the passenger position jumps to the car on TripStarted; that is expected here.',
  expected:
    'Exactly one ride gets the isolated car; the other gets another car or NO_DRIVER; never two simultaneous pending offers for the same car.',
  async run(ctx) {
    const initial = ctx.store.getState()
    const car = isolatedDriver(initial)
    const passengers = freePassengers(initial)
    if (!car || passengers.length < 3) {
      throw new ScenarioPrecondition(
        'No isolated car (or fewer than 3 free passengers). In the Simulator tab use "Few cars (20)", wait 35 s and try again.',
      )
    }

    const [p1, p2] = passengers
    const pickup = offsetPoint(car.position, 30, 45)
    const pickup2 = offsetPoint(pickup, 5, 45)
    const dest = pickDestination(initial, pickup, [p1.id, p2.id])
    ctx.log(
      'info',
      'Car ' +
        car.driverId +
        ' isolated; passengers ' +
        p1.id +
        ' and ' +
        p2.id +
        '; pickups are 30 m and 35 m from the car.',
    )

    const rides: string[] = []
    const accepted = new Set<string>()
    const accepts: Array<Promise<void>> = []
    const unsubscribe = ctx.store.subscribeEvents((event: Envelope) => {
      if (event.type !== 'DriverOffered') return
      if (!rides.includes(event.ride_id)) return
      if (accepted.has(event.payload.offer_id)) return
      accepted.add(event.payload.offer_id)
      const { offer_id: offerId, driver_id: driverId, seq, round } = event.payload
      accepts.push(
        (async () => {
          const accept = await scenarioAccept({ data: { offerId, driverId } })
          const label = accept.result.ok
            ? '200 ' + accept.result.data.status
            : accept.result.status + ' ' + accept.result.error
          ctx.log(
            accept.result.ok ? 'ok' : 'warn',
            'Auto-accept ' + offerId.slice(0, 12) + '… (driver ' + driverId + ', seq ' + seq + ', round ' + round + '): ' + label,
          )
        })(),
      )
    })

    try {
      const request = (passengerId: number, at: typeof pickup) =>
        scenarioRequestRide({
          data: {
            passenger_id: passengerId,
            pickup: at,
            dest,
            idempotencyKey: scenarioKey('two-requests'),
          },
        })
      const [a, b] = await Promise.all([request(p1.id, pickup), request(p2.id, pickup2)])
      if (!a.ok || !b.ok) {
        const errors = [a.ok ? null : a.status + ' ' + a.error, b.ok ? null : b.status + ' ' + b.error]
          .filter(Boolean)
          .join(' / ')
        throw new Error('request failed: ' + errors)
      }
      rides.push(a.data.ride_id, b.data.ride_id)
      ctx.log('info', 'Rides ' + a.data.ride_id.slice(0, 8) + '… and ' + b.data.ride_id.slice(0, 8) + '… requested')

      await waitFor(() => rides.every((id) => rideSettled(ctx.store, id)), 180_000, ctx.signal)
      await Promise.allSettled(accepts)
      await sleep(500, ctx.signal)

      const outcomes = rides.map((id) => rideOutcome(ctx.store, id))
      const timeline = offerTimeline(ctx.events, rides)
      const evaluation = evaluateTwoRequests({
        driverId: car.driverId,
        outcomes,
        timeline,
        invariantViolations: ctx.invariantViolations.length,
      })
      for (const reason of evaluation.reasons) ctx.log('fail', reason)
      ctx.log(
        'info',
        'Outcomes: ' +
          outcomes
            .map(
              (outcome) =>
                outcome.rideId.slice(0, 8) +
                '…=' +
                outcome.status +
                (outcome.driverId === undefined ? '' : '(d' + outcome.driverId + ')'),
            )
            .join(', '),
      )
      ctx.log('info', 'Timeline: ' + describeTimeline(timeline))
      return evaluation.verdict
    } finally {
      unsubscribe()
      await cleanupRides(ctx, rides)
    }
  },
}