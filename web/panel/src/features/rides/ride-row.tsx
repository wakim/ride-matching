import { useEffect, useRef, useState } from 'react'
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
import { notifyError, notifyUnexpected } from './feedback'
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

  async function run(action: RideAction): Promise<void> {
    let reason: string | undefined
    if (action === 'cancel') {
      const answer = window.prompt('Reason for cancellation', 'cancelado pelo operador')
      if (answer === null) return
      reason = answer
    }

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
      if (action === 'cancel') {
        const response = await cancelRide({
          data: { rideId: ride.id, reason: reason ?? 'cancelado pelo operador' },
        })
        if (!response.ok) {
          notifyError(context, response)
          return
        }
        toast.success('Canceled')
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
                  void run(key)
                }}
              >
                <Icon /> {inflight === key ? 'sending…' : label}
              </Button>
            )
          })}
        </div>
      )}
    </div>
  )
}