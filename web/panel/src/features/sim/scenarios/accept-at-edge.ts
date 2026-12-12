import { getSimConfig, scenarioAccept, scenarioRequestRide, type TimedAccept } from '../server'
import {
  cleanupRides,
  scenarioKey,
  shortId,
  sleep,
  type Scenario,
} from './engine'
import { freePassengers, pickDestination } from '../pick'

export interface EdgeInput {
  accept: TimedAccept
  assignedForOffer: boolean
  expiredForOffer: boolean
  onTripWithoutAssigned: boolean
}

export type EdgeClass = 'assigned' | 'not-current' | 'lost' | 'fail'

export function describeAccept(accept: TimedAccept): string {
  return accept.result.ok
    ? '200 ' + accept.result.data.status
    : accept.result.status + ' ' + accept.result.error
}

/**
 * Pure classification of one accept-at-the-edge attempt:
 * - 200 ASSIGNED → DriverAssigned followed and OfferExpired never appeared;
 * - 409 offer_not_current → OfferExpired arrived (or had already arrived);
 * - 409 offer_lost → no assignment, OfferExpired arrived;
 * - DriverAssigned AND OfferExpired for the same offer, or a car ON_TRIP
 *   without a DriverAssigned event → fail.
 */
export function classifyEdgeRun(input: EdgeInput): { cls: EdgeClass; reasons: string[] } {
  const reasons: string[] = []
  const result = input.accept.result

  if (input.assignedForOffer && input.expiredForOffer) {
    reasons.push('DriverAssigned and OfferExpired appeared for the same offer')
  }
  if (input.onTripWithoutAssigned) {
    reasons.push('driver is ON_TRIP without a DriverAssigned event (invariant I3)')
  }

  let cls: EdgeClass
  if (result.ok) {
    if (result.data.status !== 'ASSIGNED') {
      cls = 'fail'
      reasons.push('200 with status ' + result.data.status)
    } else if (!input.assignedForOffer) {
      cls = 'fail'
      reasons.push('200 ASSIGNED but no DriverAssigned event was seen')
    } else if (input.expiredForOffer) {
      cls = 'fail'
      reasons.push('200 ASSIGNED but the offer also expired')
    } else {
      cls = 'assigned'
    }
  } else if (result.status === 409 && result.error === 'offer_not_current') {
    cls = input.expiredForOffer ? 'not-current' : 'fail'
    if (!input.expiredForOffer) reasons.push('409 offer_not_current but no OfferExpired event was seen')
  } else if (result.status === 409 && result.error === 'offer_lost') {
    if (input.assignedForOffer) {
      cls = 'fail'
      reasons.push('409 offer_lost but DriverAssigned appeared')
    } else if (!input.expiredForOffer) {
      cls = 'fail'
      reasons.push('409 offer_lost but no OfferExpired event was seen')
    } else {
      cls = 'lost'
    }
  } else {
    cls = 'fail'
    reasons.push('unexpected accept result: ' + describeAccept(input.accept))
  }

  if (reasons.length > 0) cls = 'fail'
  return { cls, reasons }
}

/** Round-trip estimate with a lightweight call (getSimConfig). */
async function estimateRtt(): Promise<number> {
  const started = Date.now()
  await getSimConfig()
  return Date.now() - started
}

export const acceptAtEdge: Scenario = {
  id: 'accept-at-edge',
  title: 'Accept at 9.9 seconds',
  description:
    'Accepts an offer 100 ms before expires_at, compensating half of the estimated RTT. Repeats N times and counts the outcomes. ' +
    'With TIME_WARP > 1 the window is proportionally shorter; the observed offer duration is logged.',
  expected:
    '200 ASSIGNED with DriverAssigned and no OfferExpired, or 409 offer_not_current/offer_lost with OfferExpired. Never DriverAssigned AND OfferExpired for the same offer.',
  async run(ctx) {
    const counts = new Map<EdgeClass, number>()
    let failures = 0
    let completed = 0

    for (let iteration = 1; iteration <= ctx.iterations; iteration++) {
      const initial = ctx.store.getState()
      const passenger = freePassengers(initial)[0]
      if (!passenger) {
        ctx.log('warn', 'No free passenger; stopping after ' + completed + ' iteration(s)')
        break
      }
      const dest = pickDestination(initial, passenger.position, [passenger.id])
      let rideId: string | undefined

      try {
        const request = await scenarioRequestRide({
          data: {
            passenger_id: passenger.id,
            pickup: passenger.position,
            dest,
            idempotencyKey: scenarioKey('accept-at-edge'),
          },
        })
        if (!request.ok) throw new Error('request failed: ' + request.status + ' ' + request.error)
        rideId = request.data.ride_id

        const offer = await ctx.waitForEvent(
          (event) => event.type === 'DriverOffered' && event.ride_id === rideId,
          60_000,
        )
        if (offer.type !== 'DriverOffered') throw new Error('unreachable')

        const expiresAt = Date.parse(offer.payload.expires_at)
        const observedWindowMs = expiresAt - Date.parse(offer.occurred_at)
        const rttMs = await estimateRtt()
        const waitMs = expiresAt - 100 - rttMs / 2 - ctx.serverNow()
        ctx.log(
          'info',
          '#' +
            iteration +
            ': offer ' +
            shortId(offer.payload.offer_id) +
            ', observed window ' +
            observedWindowMs +
            ' ms, estimated RTT ' +
            rttMs +
            ' ms',
        )
        if (waitMs > 0) await sleep(waitMs, ctx.signal)

        const remainingAtSend = expiresAt - ctx.serverNow()
        ctx.log(
          'info',
          '#' +
            iteration +
            ': sending with ~' +
            Math.round(remainingAtSend) +
            ' ms remaining (target: expires_at - 100 ms - RTT/2)',
        )

        const accept = await scenarioAccept({
          data: { offerId: offer.payload.offer_id, driverId: offer.payload.driver_id },
        })
        ctx.log(
          accept.result.ok ? 'ok' : 'warn',
          '#' +
            iteration +
            ': ' +
            describeAccept(accept) +
            '; sent_ms=' +
            accept.sent_ms +
            ' server_ms=' +
            accept.server_ms +
            ' rtt=' +
            accept.rtt_ms +
            ' ms',
        )

        await sleep(5000, ctx.signal)
        const rideEvents = ctx.events.filter((event) => event.ride_id === rideId)
        const assignedForOffer = rideEvents.some(
          (event) =>
            event.type === 'DriverAssigned' &&
            event.payload.offer_id === offer.payload.offer_id,
        )
        const expiredForOffer = rideEvents.some(
          (event) =>
            event.type === 'OfferExpired' && event.payload.offer_id === offer.payload.offer_id,
        )
        const assignedAny = rideEvents.some((event) => event.type === 'DriverAssigned')
        const stateAfter = ctx.store.getState()
        const ride = stateAfter.rides[rideId] ?? stateAfter.finished.find((r) => r.id === rideId)
        const onTripWithoutAssigned =
          ride?.driver_id !== undefined &&
          stateAfter.driverStatus[ride.driver_id] === 'ON_TRIP' &&
          !assignedAny

        const classification = classifyEdgeRun({
          accept,
          assignedForOffer,
          expiredForOffer,
          onTripWithoutAssigned,
        })
        completed += 1
        counts.set(classification.cls, (counts.get(classification.cls) ?? 0) + 1)
        if (classification.cls === 'fail') {
          failures += 1
          for (const reason of classification.reasons) {
            ctx.log('fail', '#' + iteration + ': ' + reason)
          }
        } else {
          ctx.log('ok', '#' + iteration + ': outcome ' + classification.cls)
        }
      } finally {
        if (rideId) await cleanupRides(ctx, [rideId])
      }
    }

    const summary =
      [...counts.entries()].map(([key, value]) => key + '=' + value).join(', ') || 'nothing ran'
    ctx.log(failures > 0 ? 'fail' : completed > 0 ? 'ok' : 'warn', 'Outcomes: ' + summary)
    if (failures > 0) return 'fail'
    return completed > 0 ? 'pass' : 'inconclusive'
  },
}