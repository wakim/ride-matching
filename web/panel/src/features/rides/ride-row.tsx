import { useEffect, useRef, useState, type FormEvent } from 'react'
import { Copy, ExternalLink, Flag, MapPin, Play, X } from 'lucide-react'
import { toast } from 'sonner'
import { Badge } from '~/components/ui/badge'
import { Button } from '~/components/ui/button'
import { serverNow } from '~/lib/clock'
import type { RideStatus } from '~/lib/contracts'
import { haversine } from '~/lib/geo'
import type { RideState } from '~/lib/reconcile'
import { usePanelStore } from '~/lib/store'
import { cn } from '~/lib/utils'
import { isTerminal, validActions, type RideAction } from './actions'
import { Dialog } from './dialog'
import { failureText, notifyError, notifyUnexpected } from './feedback'
import { cancelRide, completeRide, markArrived, setRideMode, startRide } from './server'
import { useRidesFeatureStore } from './store'

type BadgeVariant = 'default' | 'secondary' | 'destructive' | 'outline'

const STATUS_VARIANT: Record<RideStatus, BadgeVariant> = {
  REQUESTED: 'secondary',
  MATCHING: 'secondary',
  ASSIGNED: 'default',
  ARRIVED: 'default',
  IN_PROGRESS: 'default',
  COMPLETED: 'outline',
  CANCELLED: 'destructive',
  NO_SHOW: 'destructive',
  NO_DRIVER: 'destructive',
}

const ACTION_BUTTONS: Array<{
  key: RideAction
  label: string
  Icon: typeof Flag
}> = [
  { key: 'arrived', label: 'Arrived', Icon: MapPin },
  { key: 'start', label: 'Start', Icon: Play },
  { key: 'finish', label: 'Finish', Icon: Flag },
  { key: 'cancel', label: 'Cancel', Icon: X },
]

export function formatBRL(cents: number): string {
  return new Intl.NumberFormat('pt-BR', { style: 'currency', currency: 'BRL' }).format(
    cents / 100,
  )
}

/** Preset reasons of the cancel dialog; `Other` needs the free-text field. */
const CANCEL_REASONS = ['Passenger no-show', 'Wrong pickup point', 'Driver requested', 'Other'] as const
type CancelReason = (typeof CANCEL_REASONS)[number]

function CancelRideDialog({
  ride,
  open,
  onClose,
}: {
  ride: RideState
  open: boolean
  onClose: () => void
}) {
  const [preset, setPreset] = useState<CancelReason | null>(null)
  const [other, setOther] = useState('')
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<string | null>(null)

  // Every opening starts from a clean form.
  useEffect(() => {
    if (!open) return
    setPreset(null)
    setOther('')
    setPending(false)
    setError(null)
  }, [open])

  const shortId = ride.id.slice(0, 8)
  const context = `Ride ${shortId}…`
  // The payload reason is the preset label, or the free text for `Other`.
  const reason = preset === 'Other' ? other.trim() : (preset ?? '')
  const canSubmit = preset !== null && reason.length > 0 && !pending

  async function submit(event: FormEvent<HTMLFormElement>): Promise<void> {
    event.preventDefault()
    if (!canSubmit) return
    setPending(true)
    setError(null)
    try {
      const response = await cancelRide({ data: { rideId: ride.id, reason } })
      if (!response.ok) {
        setError(failureText(response))
        notifyError(context, response)
        return
      }
      toast.success('Canceled')
      onClose()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      notifyUnexpected(context, err)
    } finally {
      setPending(false)
    }
  }

  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!pending) onClose()
      }}
      title="Cancel ride"
      description={
        <>
          Ride <span className="font-mono">{shortId}…</span> · passenger {ride.passenger_id}
        </>
      }
    >
      <form onSubmit={(event) => void submit(event)} className="flex flex-col gap-3 text-xs">
        <fieldset className="flex flex-col gap-1.5">
          <legend className="mb-1 text-muted-foreground">Reason (required)</legend>
          {CANCEL_REASONS.map((label) => (
            <label
              key={label}
              className="flex cursor-pointer items-center gap-2 rounded-md border px-2 py-1.5 has-[:checked]:border-primary has-[:checked]:bg-accent"
            >
              <input
                type="radio"
                name="cancel-reason"
                value={label}
                checked={preset === label}
                onChange={() => setPreset(label)}
                className="accent-primary"
              />
              {label}
            </label>
          ))}
        </fieldset>

        {preset === 'Other' && (
          <textarea
            value={other}
            onChange={(event) => setOther(event.target.value)}
            rows={3}
            required
            autoFocus
            placeholder="Describe the reason"
            className="w-full resize-none rounded-md border bg-transparent px-2 py-1.5 text-xs outline-none focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50"
          />
        )}

        {error && (
          <p
            role="alert"
            className="rounded-md border border-destructive/50 bg-destructive/10 px-2 py-1.5 text-destructive"
          >
            {error}
          </p>
        )}

        <div className="flex justify-end gap-2 pt-1">
          <Button type="button" variant="outline" size="sm" disabled={pending} onClick={onClose}>
            Back
          </Button>
          <Button type="submit" variant="destructive" size="sm" disabled={!canSubmit}>
            {pending ? 'Canceling…' : 'Cancel ride'}
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

function useSecondsSince(timestamp: string): number {
  const [now, setNow] = useState(() => serverNow())
  useEffect(() => {
    const timer = setInterval(() => setNow(serverNow()), 1000)
    return () => clearInterval(timer)
  }, [])
  return Math.max(0, Math.floor((now - Date.parse(timestamp)) / 1000))
}

export function RideRow({ ride, finished = false }: { ride: RideState; finished?: boolean }) {
  const car = usePanelStore((state) =>
    ride.driver_id === undefined ? undefined : state.positions[`driver:${ride.driver_id}`],
  )
  const highlightRide = useRidesFeatureStore((state) => state.highlightRide)
  const isHighlighted = useRidesFeatureStore((state) => state.highlightedRideId === ride.id)
  const ageSeconds = useSecondsSince(ride.created_at)
  const [inflight, setInflight] = useState<RideAction | 'mode' | null>(null)
  const [cancelOpen, setCancelOpen] = useState(false)

  const statusRef = useRef(ride.status)
  useEffect(() => {
    if (statusRef.current !== ride.status) {
      statusRef.current = ride.status
      setInflight((current) => (current === 'mode' ? current : null))
    }
  }, [ride.status])

  const modeRef = useRef(ride.mode)
  useEffect(() => {
    if (modeRef.current !== ride.mode) {
      modeRef.current = ride.mode
      setInflight((current) => (current === 'mode' ? null : current))
    }
  }, [ride.mode])

  const carPoint = car ? { lat: car.lat, lng: car.lng } : undefined
  const actions = validActions(ride.status, {
    mode: ride.mode,
    distanceToPickupM: carPoint ? haversine(carPoint, ride.pickup) : undefined,
    distanceToDestM: carPoint ? haversine(carPoint, ride.dest) : undefined,
  })

  const shortId = ride.id.slice(0, 8)
  const context = `Ride ${shortId}…`

  async function run(action: Exclude<RideAction, 'cancel'>): Promise<void> {
    setInflight(action)
    try {
      if (action === 'finish') {
        const response = await completeRide({ data: { rideId: ride.id } })
        if (!response.ok) {
          notifyError(context, response)
          return
        }
        toast.success(`Ride finished: ${formatBRL(response.data.fare_cents)}`)
        return
      }
      const response =
        action === 'arrived'
          ? await markArrived({ data: { rideId: ride.id } })
          : await startRide({ data: { rideId: ride.id } })
      if (!response.ok) {
        notifyError(context, response)
        return
      }
      toast.success(action === 'arrived' ? 'Arrival registered' : 'Ride started')
    } catch (error) {
      notifyUnexpected(context, error)
    } finally {
      setInflight(null)
    }
  }

  async function toggleMode(): Promise<void> {
    const target = ride.mode === 'auto' ? 'manual' : 'auto'
    setInflight('mode')
    try {
      const result = await setRideMode({ data: { rideId: ride.id, mode: target } })
      if (!result.ok) notifyError(`${context} mode`, result)
      // No optimistic update: the store changes `mode` on RideModeChanged only.
    } catch (error) {
      notifyUnexpected(`${context} mode`, error)
    } finally {
      setInflight(null)
    }
  }

  return (
    <div
      role="button"
      tabIndex={0}
      onClick={() => highlightRide(ride.id)}
      onKeyDown={(event) => {
        if (event.key === 'Enter' || event.key === ' ') highlightRide(ride.id)
      }}
      className={cn(
        'cursor-pointer rounded-md border px-3 py-2 text-xs transition-colors hover:bg-accent',
        isHighlighted && 'border-primary bg-accent',
      )}
    >
      <div className="flex flex-wrap items-center gap-2">
        <Button
          variant="ghost"
          size="icon-xs"
          title={ride.id}
          onClick={(event) => {
            event.stopPropagation()
            void navigator.clipboard?.writeText(ride.id).then(() => toast.success('Copied ride id'))
          }}
        >
          <Copy />
        </Button>
        <span className="font-mono">{shortId}…</span>
        <Badge variant={STATUS_VARIANT[ride.status]}>{ride.status}</Badge>
        <span className="text-muted-foreground">p{ride.passenger_id}</span>
        <span className="text-muted-foreground">d{ride.driver_id ?? '—'}</span>
        <span className="text-muted-foreground">v{ride.version}</span>
        {finished && ride.fare_cents !== undefined && (
          <span className="font-medium">{formatBRL(ride.fare_cents)}</span>
        )}
      </div>

      <div className="mt-1 flex flex-wrap items-center gap-2 text-muted-foreground">
        <Button
          variant="outline"
          size="xs"
          disabled={inflight === 'mode'}
          title={inflight === 'mode' ? 'applying…' : 'Toggle auto/manual'}
          onClick={(event) => {
            event.stopPropagation()
            void toggleMode()
          }}
        >
          {inflight === 'mode' ? 'applying…' : ride.mode}
        </Button>
        <span>{ageSeconds}s ago</span>
        <Button asChild variant="link" size="xs" className="h-auto p-0">
          <a
            href={`http://localhost:8233/namespaces/default/workflows/ride-${ride.id}`}
            target="_blank"
            rel="noreferrer"
            onClick={(event) => event.stopPropagation()}
          >
            Temporal <ExternalLink />
          </a>
        </Button>
      </div>

      {!isTerminal(ride.status) && (
        <div className="mt-2 flex flex-wrap gap-1">
          {ACTION_BUTTONS.map(({ key, label, Icon }) => {
            const availability = actions[key]
            return (
              <Button
                key={key}
                size="xs"
                variant={key === 'cancel' ? 'destructive' : 'secondary'}
                disabled={!availability.enabled || inflight !== null}
                title={availability.enabled ? label : (availability.reason ?? label)}
                onClick={(event) => {
                  event.stopPropagation()
                  if (key === 'cancel') {
                    setCancelOpen(true)
                    return
                  }
                  void run(key)
                }}
              >
                <Icon /> {inflight === key ? 'sending…' : label}
              </Button>
            )
          })}
        </div>
      )}

      <CancelRideDialog ride={ride} open={cancelOpen} onClose={() => setCancelOpen(false)} />
    </div>
  )
}