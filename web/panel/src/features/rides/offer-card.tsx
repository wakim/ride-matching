import { useState } from 'react'
import { Check, LocateFixed, X } from 'lucide-react'
import { toast } from 'sonner'
import { Badge } from '~/components/ui/badge'
import { Button } from '~/components/ui/button'
import { Card, CardContent } from '~/components/ui/card'
import type { OfferState } from '~/lib/reconcile'
import { haversine } from '~/lib/geo'
import { usePanelStore } from '~/lib/store'
import { useCountdown } from './countdown'
import { Dialog } from './dialog'
import { failureText, notifyError, notifyUnexpected } from './feedback'
import { useFocusEntity } from './map-overlay'
import { useRidesFeatureStore } from './store'
import { acceptOffer, rejectOffer } from './server'

/** Discrete widths keep the progress bar free of inline `style` props. */
const BAR_WIDTHS = ['w-full', 'w-3/4', 'w-1/2', 'w-1/4', 'w-0'] as const

export function OfferCard({ offer }: { offer: OfferState }) {
  const [pending, setPending] = useState<'accept' | 'reject' | null>(null)
  const [rejectOpen, setRejectOpen] = useState(false)
  const [rejectError, setRejectError] = useState<string | null>(null)
  const ride = usePanelStore((state) => state.rides[offer.ride_id])
  const car = usePanelStore((state) => state.positions[`driver:${offer.driver_id}`])
  const isDriverFollowed = useRidesFeatureStore(
    (state) => state.followDriverId === offer.driver_id,
  )
  const focusEntity = useFocusEntity()
  const countdown = useCountdown(offer.expires_at)
  const seq = offer.seq ?? Number(offer.id.split(':').pop() ?? 0)

  const distanceM =
    offer.distance_m !== undefined
      ? offer.distance_m
      : ride && car
        ? haversine({ lat: car.lat, lng: car.lng }, ride.pickup)
        : undefined
  const distanceLabel =
    distanceM === undefined ? '—' : `${Math.round(distanceM)} m from pickup`
  const barWidth = BAR_WIDTHS[Math.min(4, Math.floor((1 - countdown.progress) * 5))]

  /** Returns null on success, or the error text to keep visible in the reject dialog. */
  async function respond(kind: 'accept' | 'reject'): Promise<string | null> {
    const short = `${offer.ride_id.slice(0, 8)}…:${seq}`
    const context = `${kind === 'accept' ? 'Accept' : 'Reject'} offer ${short}`
    setPending(kind)
    try {
      const input = { offerId: offer.id, driverId: offer.driver_id }
      const result =
        kind === 'accept'
          ? await acceptOffer({ data: input })
          : await rejectOffer({ data: input })
      if (result.ok) {
        toast.success(`${kind === 'accept' ? 'Accepted' : 'Rejected'} offer ${short}`)
        return null
      }
      notifyError(context, result)
      return failureText(result)
    } catch (error) {
      notifyUnexpected(context, error)
      return error instanceof Error ? error.message : String(error)
    } finally {
      setPending(null)
    }
  }

  async function confirmReject(): Promise<void> {
    const failure = await respond('reject')
    if (failure === null) {
      setRejectOpen(false)
      return
    }
    setRejectError(failure)
  }

  const busy = pending !== null
  const disabled = countdown.expiring || busy

  return (
    <Card className="gap-3 py-4">
      <CardContent className="flex flex-col gap-2 px-4 text-xs">
        <div className="flex items-center justify-between gap-2">
          <Button
            variant={isDriverFollowed ? 'default' : 'secondary'}
            size="xs"
            aria-pressed={isDriverFollowed}
            title={
              isDriverFollowed
                ? 'Stop following the driver'
                : 'Follow the driver on the map'
            }
            onClick={() => {
              if (!focusEntity(`driver:${offer.driver_id}`)) {
                toast.info('Driver position not available yet')
              }
            }}
          >
            <LocateFixed /> Driver {offer.driver_id}
          </Button>
          <span className="font-mono text-muted-foreground">Ride {offer.ride_id.slice(0, 8)}…</span>
        </div>

        <div className="flex items-center justify-between gap-2">
          <span>
            Round {offer.round} · offer {seq}
          </span>
          <span className="text-muted-foreground">{distanceLabel}</span>
        </div>

        <div className="flex items-center justify-between gap-2">
          <span className="font-medium tabular-nums">{countdown.label}</span>
          {countdown.expiring ? (
            <Badge variant="secondary">expiring…</Badge>
          ) : (
            <div className="h-1.5 w-24 overflow-hidden rounded-full bg-muted">
              <div className={`h-full rounded-full bg-warning ${barWidth}`} />
            </div>
          )}
        </div>

        <div className="flex gap-2 pt-1">
          <Button
            size="sm"
            className="flex-1"
            disabled={disabled}
            title={countdown.expiring ? 'Offer expired' : undefined}
            onClick={() => void respond('accept')}
          >
            <Check /> {pending === 'accept' ? 'sending…' : 'Accept'}
          </Button>
          <Button
            size="sm"
            variant="outline"
            className="flex-1"
            disabled={disabled}
            title={countdown.expiring ? 'Offer expired' : undefined}
            onClick={() => {
              setRejectError(null)
              setRejectOpen(true)
            }}
          >
            <X /> Reject
          </Button>
        </div>

        <Dialog
          open={rejectOpen}
          onClose={() => {
            if (pending === null) setRejectOpen(false)
          }}
          title="Reject offer"
          description="The offer leaves this matching round. The ride keeps looking for a driver."
        >
          <div className="flex flex-col gap-2 text-xs">
            <div className="flex items-center justify-between gap-2 rounded-md border px-2 py-1.5">
              <span className="text-muted-foreground">Driver</span>
              <span className="font-mono">driver {offer.driver_id}</span>
            </div>
            <div className="flex items-center justify-between gap-2 rounded-md border px-2 py-1.5">
              <span className="text-muted-foreground">Offer</span>
              <span className="font-mono">{offer.id}</span>
            </div>

            {rejectError && (
              <p
                role="alert"
                className="rounded-md border border-destructive/50 bg-destructive/10 px-2 py-1.5 text-destructive"
              >
                {rejectError}
              </p>
            )}

            <div className="flex justify-end gap-2 pt-1">
              <Button
                variant="outline"
                size="sm"
                disabled={pending !== null}
                onClick={() => setRejectOpen(false)}
              >
                Keep
              </Button>
              <Button
                variant="destructive"
                size="sm"
                disabled={pending !== null}
                onClick={() => void confirmReject()}
              >
                {pending === 'reject' ? 'Rejecting…' : 'Reject offer'}
              </Button>
            </div>
          </div>
        </Dialog>
      </CardContent>
    </Card>
  )
}