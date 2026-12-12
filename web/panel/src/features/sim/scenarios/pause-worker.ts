import {
  pauseWorker as pauseWorkerRequest,
  scenarioAccept,
  scenarioRequestRide,
} from '../server'
import {
  cleanupRides,
  maxPendingOffers,
  offerTimeline,
  rideOutcome,
  scenarioKey,
  shortId,
  sleep,
  ScenarioPrecondition,
  type Evaluation,
  type OfferTimelineEntry,
  type Scenario,
} from './engine'
import { freePassengers, isolatedDriver, offsetPoint, pickDestination } from '../pick'

export interface PauseWorkerInput {
  driverId: number
  rides: Array<{ rideId: string; label: 'A' | 'B'; status: string; driverId?: number }>
  timeline: OfferTimelineEntry[]
  invariantViolations: number
}

/**
 * Pure verdict: exactly one of A/B received DriverOffered for the car, the car
 * never had two pending offers, it is in at most one active ride and the
 * invariant checker stayed clean. It checks the single-winner invariant, not
 * which ride won (CHANGES.md C27).
 */
export function evaluatePauseWorker(input: PauseWorkerInput): Evaluation {
  const reasons: string[] = []

  const offeredRides = new Set(
    input.timeline
      .filter((entry) => entry.type === 'DriverOffered' && entry.driverId === input.driverId)
      .map((entry) => entry.rideId),
  )
  if (offeredRides.size !== 1) {
    reasons.push(
      'expected DriverOffered for exactly one of A/B, got ' + offeredRides.size,
    )
  }

  const pending = maxPendingOffers(input.timeline, input.driverId)
  if (pending.max > 1) {
    reasons.push('driver ' + input.driverId + ' had ' + pending.max + ' simultaneous pending offers')
  }

  const active = input.rides.filter(
    (ride) =>
      ride.driverId === input.driverId &&
      ['ASSIGNED', 'ARRIVED', 'IN_PROGRESS'].includes(ride.status),
  )
  if (active.length > 1) {
    reasons.push('driver ' + input.driverId + ' is in ' + active.length + ' active rides')
  }

  if (input.invariantViolations > 0) {
    reasons.push(input.invariantViolations + ' invariant violation(s) during the run')
  }

  return { verdict: reasons.length === 0 ? 'pass' : 'fail', reasons }
}

export const pauseWorker: Scenario = {
  id: 'pause-worker',
  title: 'Pause reservations for 35 s',
  description:
    'Global debug pause inside ReserveDriver, after the Valkey lock and before the UPDATE in Postgres: A freezes holding the lock, the 30 s lock expires, B reserves the same car and also freezes. ' +
    'The pause is GLOBAL: no ride in the cluster receives a new offer for 35 s, so run nothing else meanwhile.',
  expected:
    'At the end exactly one of A/B gets DriverOffered for the car (Postgres decides, either one can win), never two pending offers, and the car is in at most one active ride.',
  async run(ctx) {
    const initial = ctx.store.getState()
    const car = isolatedDriver(initial)
    const passengers = freePassengers(initial)
    if (!car || passengers.length < 2) {
      throw new ScenarioPrecondition(
        'No isolated car (or fewer than 2 free passengers). In the Simulator tab use "Few cars (20)", wait 35 s and try again.',
      )
    }

    const [p1, p2] = passengers
    const pickup = offsetPoint(car.position, 30, 45)
    const dest = pickDestination(initial, pickup, [p1.id, p2.id])
    const rides: string[] = []
    let rideA: string | undefined
    let rideB: string | undefined
    const accepted = new Set<string>()
    const accepts: Array<Promise<void>> = []

    const unsubscribe = ctx.store.subscribeEvents((event) => {
      if (event.type !== 'DriverOffered') return
      if (event.ride_id !== rideB) return
      if (accepted.has(event.payload.offer_id)) return
      accepted.add(event.payload.offer_id)
      const { offer_id: offerId, driver_id: driverId } = event.payload
      accepts.push(
        (async () => {
          const accept = await scenarioAccept({ data: { offerId, driverId } })
          ctx.log(
            accept.result.ok ? 'ok' : 'warn',
            'Auto-accept B ' + shortId(offerId) + ' (driver ' + driverId + '): ' + (accept.result.ok ? '200 ' + accept.result.data.status : accept.result.status + ' ' + accept.result.error),
          )
        })(),
      )
    })

    try {
      const pause = await pauseWorkerRequest({ data: { seconds: 35 } })
      if (!pause.ok) {
        ctx.log(
          'fail',
          'POST /debug/pause → ' +
            pause.status +
            ' ' +
            pause.error +
            (pause.status === 404 ? ' (requires DEV_MODE=true)' : ''),
        )
        return 'fail'
      }
      ctx.log('ok', 'POST /debug/pause → 204. Every reservation in the cluster is frozen for 35 s.')
      const pauseStart = ctx.serverNow()

      const a = await scenarioRequestRide({
        data: {
          passenger_id: p1.id,
          pickup,
          dest,
          idempotencyKey: scenarioKey('pause-worker-a'),
        },
      })
      if (!a.ok) throw new Error('request A failed: ' + a.status + ' ' + a.error)
      rideA = a.data.ride_id
      rides.push(rideA)
      ctx.log('info', 'A = ' + shortId(rideA) + ' created; its ReserveDriver should hold the lock and freeze before the offer')

      await sleep(Math.max(0, 31_000 - (ctx.serverNow() - pauseStart)), ctx.signal)
      ctx.log('info', "31 s into the pause: A's 30 s lock has expired; creating B at the same point")

      const b = await scenarioRequestRide({
        data: {
          passenger_id: p2.id,
          pickup,
          dest,
          idempotencyKey: scenarioKey('pause-worker-b'),
        },
      })
      if (!b.ok) throw new Error('request B failed: ' + b.status + ' ' + b.error)
      rideB = b.data.ride_id
      rides.push(rideB)
      ctx.log('info', 'B = ' + shortId(rideB) + ' created; its offers are accepted automatically')

      await sleep(Math.max(0, 50_000 - (ctx.serverNow() - pauseStart)), ctx.signal)
      await Promise.allSettled(accepts)
      await sleep(1000, ctx.signal)

      const outcomes = [rideA, rideB].map((rideId, index) => ({
        label: (index === 0 ? 'A' : 'B') as 'A' | 'B',
        ...rideOutcome(ctx.store, rideId),
      }))
      const timeline = offerTimeline(ctx.events, rides)
      const evaluation = evaluatePauseWorker({
        driverId: car.driverId,
        rides: outcomes,
        timeline,
        invariantViolations: ctx.invariantViolations.length,
      })
      for (const reason of evaluation.reasons) ctx.log('fail', reason)
      ctx.log(
        'info',
        'Outcomes: ' + outcomes.map((o) => o.label + '=' + o.status + (o.driverId === undefined ? '' : '(d' + o.driverId + ')')).join(', '),
      )
      ctx.log(
        'info',
        'Timeline: ' +
          (timeline.map((entry) => entry.type + '(' + entry.offerId.slice(-4) + ', d' + entry.driverId + ', ' + entry.rideId.slice(0, 6) + '…)').join(' → ') || 'no offer events'),
      )
      ctx.log(
        'info',
        'The contract narrates "B reserves, A gets ErrDriverTaken", but both freeze at the same point and either can win: this checks the single-winner invariant, not the winner.',
      )
      return evaluation.verdict
    } finally {
      unsubscribe()
      await cleanupRides(ctx, rides)
    }
  },
}