import { useCallback, useEffect, useRef, useState } from 'react'
import { MapPin, Route as RouteIcon, User, X } from 'lucide-react'
import { toast } from 'sonner'
import { Badge } from '~/components/ui/badge'
import { Button } from '~/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '~/components/ui/card'
import type { LatLng } from '~/lib/contracts'
import { haversine, RIO_BBOX } from '~/lib/geo'
import { hydrateRide } from '~/lib/reconcile'
import { formatDistance, formatDuration } from '~/lib/route'
import { usePanelStore } from '~/lib/store'
import { getRide, getRoute } from '~/server/functions'
import { useEntityClick, useMapClick, type EntityClickEvent } from '~/map/map-context'
import { notifyError, notifyNetworkRetry, notifyUnexpected } from './feedback'
import { requestRide, setRideMode } from './server'
import { useRidesFeatureStore } from './store'

const MIN_DISTANCE_M = 300
const SNAPSHOT_FALLBACK_MS = 5000

/** Rio bbox in [lng, lat] order from docs/contracts/config.md. */
export function insideRioBBox(point: LatLng): boolean {
  const [minLng, minLat, maxLng, maxLat] = RIO_BBOX
  return (
    point.lng >= minLng && point.lng <= maxLng && point.lat >= minLat && point.lat <= maxLat
  )
}

/**
 * Ride-request flow inside the Rides tab: pick a passenger on the map, then a
 * destination, confirm. The map overlay draws the selection and its route.
 */
export function RequestRide() {
  const requesting = useRidesFeatureStore((state) => state.requesting)
  const selection = useRidesFeatureStore((state) => state.selection)
  const defaultMode = useRidesFeatureStore((state) => state.defaultMode)
  const selectPassenger = useRidesFeatureStore((state) => state.selectPassenger)
  const setDestination = useRidesFeatureStore((state) => state.setDestination)
  const clearSelection = useRidesFeatureStore((state) => state.clearSelection)
  const stopRequesting = useRidesFeatureStore((state) => state.stopRequesting)
  const markRequestResult = useRidesFeatureStore((state) => state.markRequestResult)
  const rotateIdempotencyKey = useRidesFeatureStore((state) => state.rotateIdempotencyKey)
  const markRequested = useRidesFeatureStore((state) => state.markRequested)
  const addPending = useRidesFeatureStore((state) => state.addPending)
  const removePending = useRidesFeatureStore((state) => state.removePending)
  const highlightRide = useRidesFeatureStore((state) => state.highlightRide)
  const passengerPosition = usePanelStore((state) =>
    selection ? state.positions[`passenger:${selection.passengerId}`] : undefined,
  )
  const activeRide = usePanelStore((state) =>
    selection
      ? Object.values(state.rides).find((ride) => ride.passenger_id === selection.passengerId)
      : undefined,
  )
  const [submitting, setSubmitting] = useState(false)
  const submittingRef = useRef(false)
  const timers = useRef(new Set<ReturnType<typeof setTimeout>>())

  useEffect(
    () => () => {
      for (const timer of timers.current) clearTimeout(timer)
    },
    [],
  )

  const onEntityClick = useCallback(
    (event: EntityClickEvent) => {
      if (event.kind !== 'passenger') return
      const feature = useRidesFeatureStore.getState()
      // Pick the passenger while waiting for one, or replace it while choosing
      // the destination. Once the destination is set the selection is kept.
      const picking =
        feature.requesting ||
        (feature.selection !== null && feature.selection.phase === 'dest')
      if (!picking) return
      if (feature.selection?.passengerId === event.num) return
      const panel = usePanelStore.getState()
      if (Object.values(panel.rides).some((ride) => ride.passenger_id === event.num)) {
        toast.error('Passenger already has an active ride')
        return
      }
      const position = panel.positions[`passenger:${event.num}`]
      if (!position) {
        toast.error('Passenger position unavailable')
        return
      }
      selectPassenger(event.num, { lat: position.lat, lng: position.lng })
    },
    [selectPassenger],
  )

  const onMapClick = useCallback(
    (point: LatLng) => {
      const current = useRidesFeatureStore.getState().selection
      // A click can also retarget the destination while it is being confirmed.
      if (!current || (current.phase !== 'dest' && current.phase !== 'confirm')) return
      if (!insideRioBBox(point)) {
        toast.error('Destination is outside the Rio area')
        return
      }
      if (haversine(current.pickup, point) < MIN_DISTANCE_M) {
        toast.error('Destination must be at least 300 m from the pickup')
        return
      }
      setDestination(point)
      const from = current.pickup
      void getRoute({ data: { from, to: point } })
        .then((result) => {
          const latest = useRidesFeatureStore.getState().selection
          if (!latest?.dest || latest.dest.lat !== point.lat || latest.dest.lng !== point.lng) {
            return // The selection moved on while OSRM was answering.
          }
          const store = useRidesFeatureStore.getState()
          if (result.ok) store.setRoute(result.data)
          else store.setRouteError(`${result.error}: ${result.message}`)
        })
        .catch((error: unknown) => {
          // Best effort: the overlay falls back to the straight line.
          useRidesFeatureStore
            .getState()
            .setRouteError(error instanceof Error ? error.message : 'network')
        })
    },
    [setDestination],
  )

  useEntityClick(onEntityClick)
  useMapClick(onMapClick)

  useEffect(() => {
    if (!requesting && !selection) return
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return
      stopRequesting()
      clearSelection()
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [requesting, selection, stopRequesting, clearSelection])

  function scheduleSnapshotFallback(rideId: string): void {
    const timer = setTimeout(() => {
      timers.current.delete(timer)
      const panel = usePanelStore.getState()
      if (panel.rides[rideId] || panel.finished.some((ride) => ride.id === rideId)) {
        removePending(rideId)
        return
      }
      void getRide({ data: { id: rideId } })
        .then((result) => {
          if (result.ok) {
            usePanelStore.setState((state) => hydrateRide(state, result.data))
          } else {
            // The ride was created but never showed up: say so instead of
            // silently dropping it from the pending list.
            notifyError(`Ride ${rideId.slice(0, 8)}…`, result)
          }
          removePending(rideId)
        })
        .catch((error: unknown) => {
          removePending(rideId)
          notifyUnexpected(`Ride ${rideId.slice(0, 8)}…`, error)
        })
    }, SNAPSHOT_FALLBACK_MS)
    timers.current.add(timer)
  }

  async function submit(): Promise<void> {
    if (submittingRef.current) return
    const current = useRidesFeatureStore.getState().selection
    if (!current?.dest) return
    submittingRef.current = true
    setSubmitting(true)

    let result: Awaited<ReturnType<typeof requestRide>>
    try {
      result = await requestRide({
        data: {
          passenger_id: current.passengerId,
          pickup: current.pickup,
          dest: current.dest,
          idempotencyKey: current.idempotencyKey,
        },
      })
    } catch (error) {
      submittingRef.current = false
      setSubmitting(false)
      notifyUnexpected('Request ride', error)
      return
    }
    setSubmitting(false)

    if (!result.ok) {
      submittingRef.current = false
      if (result.status === 0 || result.error === 'network') {
        notifyNetworkRetry('Request ride', result, () => void submit())
      } else {
        notifyError('Request ride', result)
      }
      return // Keep the selection and its idempotency key.
    }

    const { ride_id: rideId, status } = result.data
    // 201 is a fresh workflow start, 200 is Temporal reporting AlreadyStarted:
    // the same key resolved to the same ride.
    const deduplicated = status === 200
    markRequestResult(rideId, status)
    markRequested(rideId)
    highlightRide(rideId)
    toast.success(deduplicated ? 'Request deduplicated into the same ride' : 'Ride created')
    if (!deduplicated) {
      addPending(rideId, Date.now())
      scheduleSnapshotFallback(rideId)
      if (defaultMode === 'manual') {
        void setRideMode({ data: { rideId, mode: 'manual' } }).then((modeResult) => {
          if (!modeResult.ok) notifyError(`Ride ${rideId.slice(0, 8)}… mode`, modeResult)
        })
      }
    }
    // Keep the selection and its key so the operator can resend the same request.
    submittingRef.current = false
  }

  if (!requesting && !selection) return null

  const passengerStatus = activeRide
    ? activeRide.status
    : passengerPosition?.phase === 'trip'
      ? 'on board'
      : 'available'
  const position = passengerPosition ?? selection?.pickup
  const routeLabel =
    selection?.routeStatus === 'loading'
      ? 'calculating…'
      : selection?.route
        ? `${formatDistance(selection.route.distanceM)} · ${formatDuration(selection.route.durationS)}`
        : selection?.routeStatus === 'error'
          ? 'unavailable (straight line)'
          : '—'

  return (
    <Card className="border-primary gap-3 py-4">
      <CardHeader className="flex flex-row items-center justify-between gap-2 px-4">
        <CardTitle className="flex items-center gap-2 text-sm">
          {selection ? <User className="size-4" /> : <MapPin className="size-4" />}
          {selection ? `Passenger ${selection.passengerId}` : 'Request ride'}
        </CardTitle>
        <Button
          variant="ghost"
          size="icon-xs"
          title="Cancel selection"
          onClick={() => {
            stopRequesting()
            clearSelection()
          }}
        >
          <X />
        </Button>
      </CardHeader>

      <CardContent className="flex flex-col gap-2 px-4 text-xs">
        {!selection ? (
          <p className="flex items-center gap-1.5 rounded-md border border-dashed px-2 py-1.5">
            <MapPin className="size-3.5 shrink-0" />
            Click a passenger on the map.
          </p>
        ) : (
          <>
            <div className="flex flex-wrap items-center gap-1.5">
              <Badge variant="secondary" className="font-mono">
                passenger:{selection.passengerId}
              </Badge>
              <Badge variant="outline">{passengerStatus}</Badge>
            </div>

            {position && (
              <span className="text-muted-foreground">
                Position {position.lat.toFixed(5)}, {position.lng.toFixed(5)}
                {passengerPosition ? ` · ${Math.round(passengerPosition.speed_kmh)} km/h` : ''}
              </span>
            )}

            {selection.phase === 'dest' ? (
              <p className="flex items-center gap-1.5 rounded-md border border-dashed px-2 py-1.5">
                <MapPin className="size-3.5 shrink-0" />
                Now click the destination on the map.
              </p>
            ) : (
              <>
                <div className="flex items-center justify-between gap-2">
                  <span>Straight line</span>
                  <span className="tabular-nums">{Math.round(selection.distanceM ?? 0)} m</span>
                </div>
                {selection.dest && (
                  <span className="text-muted-foreground">
                    Destination {selection.dest.lat.toFixed(5)}, {selection.dest.lng.toFixed(5)}
                  </span>
                )}
                <div className="flex items-center justify-between gap-2">
                  <span className="flex items-center gap-1">
                    <RouteIcon className="size-3.5" /> Route
                  </span>
                  <span className="tabular-nums">{routeLabel}</span>
                </div>
                {selection.routeStatus === 'error' && selection.routeError && (
                  <span className="text-destructive">Route error: {selection.routeError}</span>
                )}
                <span className="text-muted-foreground">
                  Click the map again to change the destination.
                </span>
                {defaultMode === 'manual' && (
                  <span className="text-muted-foreground">
                    Manual mode is applied right after creation (new rides start in auto).
                  </span>
                )}
                <div className="flex items-center gap-2 pt-1">
                  <Button size="sm" disabled={submitting || !!selection.lastRequest} onClick={() => void submit()}>
                    {submitting ? 'Sending…' : 'Confirm'}
                  </Button>
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={() => {
                      stopRequesting()
                      clearSelection()
                    }}
                  >
                    Cancel
                  </Button>
                  <Badge variant="outline" className="ml-auto font-mono text-[10px]">
                    key {selection.idempotencyKey.slice(0, 8)}
                  </Badge>
                </div>
                {selection.lastRequest && (
                  <div className="flex flex-wrap items-center gap-1.5 rounded-md border bg-muted/40 px-2 py-1.5">
                    <Badge
                      variant={selection.lastRequest.status === 201 ? 'default' : 'secondary'}
                    >
                      {selection.lastRequest.status === 201
                        ? 'created'
                        : 'deduplicated (same ride)'}
                    </Badge>
                    <span className="font-mono text-[10px]">
                      ride {selection.lastRequest.rideId.slice(0, 8)}…
                    </span>
                    <Button
                      size="xs"
                      variant="outline"
                      className="ml-auto"
                      disabled={submitting}
                      onClick={() => void submit()}
                    >
                      Resend with the same key
                    </Button>
                    <Button
                      size="xs"
                      variant="ghost"
                      disabled={submitting}
                      onClick={rotateIdempotencyKey}
                    >
                      New request
                    </Button>
                  </div>
                )}
              </>
            )}
          </>
        )}
      </CardContent>
    </Card>
  )
}