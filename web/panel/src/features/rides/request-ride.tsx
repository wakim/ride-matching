import { useCallback, useEffect, useRef, useState } from 'react'
import { MapPin, X } from 'lucide-react'
import { toast } from 'sonner'
import { Badge } from '~/components/ui/badge'
import { Button } from '~/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '~/components/ui/card'
import type { LatLng } from '~/lib/contracts'
import { haversine, RIO_BBOX } from '~/lib/geo'
import { hydrateRide } from '~/lib/reconcile'
import { usePanelStore } from '~/lib/store'
import { getRide } from '~/server/functions'
import { useEntityClick, useMapClick, type EntityClickEvent } from '~/map/map-context'
import { notifyError, notifyNetworkRetry } from './feedback'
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

/** Selection banner, confirmation panel and map click handlers. */
export function RequestRide() {
  const requesting = useRidesFeatureStore((state) => state.requesting)
  const selection = useRidesFeatureStore((state) => state.selection)
  const defaultMode = useRidesFeatureStore((state) => state.defaultMode)
  const selectPassenger = useRidesFeatureStore((state) => state.selectPassenger)
  const setDestination = useRidesFeatureStore((state) => state.setDestination)
  const clearSelection = useRidesFeatureStore((state) => state.clearSelection)
  const stopRequesting = useRidesFeatureStore((state) => state.stopRequesting)
  const markRequested = useRidesFeatureStore((state) => state.markRequested)
  const addPending = useRidesFeatureStore((state) => state.addPending)
  const removePending = useRidesFeatureStore((state) => state.removePending)
  const highlightRide = useRidesFeatureStore((state) => state.highlightRide)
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
      const feature = useRidesFeatureStore.getState()
      if (!feature.requesting || feature.selection || event.kind !== 'passenger') return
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
      if (!current || current.phase !== 'dest') return
      if (!insideRioBBox(point)) {
        toast.error('Destination is outside the Rio area')
        return
      }
      if (haversine(current.pickup, point) < MIN_DISTANCE_M) {
        toast.error('Destination must be at least 300 m from the pickup')
        return
      }
      setDestination(point)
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
      void getRide({ data: { id: rideId } }).then((result) => {
        if (result.ok) usePanelStore.setState((state) => hydrateRide(state, result.data))
        removePending(rideId)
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

    const result = await requestRide({
      data: {
        passenger_id: current.passengerId,
        pickup: current.pickup,
        dest: current.dest,
        idempotencyKey: current.idempotencyKey,
      },
    })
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

    const rideId = result.data.ride_id
    const alreadyExisted = useRidesFeatureStore.getState().requestedRideIds.includes(rideId)
    markRequested(rideId)
    addPending(rideId, Date.now())
    clearSelection()
    stopRequesting()
    highlightRide(rideId)
    toast.success(alreadyExisted ? 'Request already existed' : 'Ride created')
    scheduleSnapshotFallback(rideId)

    if (defaultMode === 'manual') {
      void setRideMode({ data: { rideId, mode: 'manual' } }).then((modeResult) => {
        if (!modeResult.ok) notifyError(`Ride ${rideId.slice(0, 8)}… mode`, modeResult)
      })
    }
    submittingRef.current = false
  }

  return (
    <>
      {(requesting || selection) && (
        <div className="pointer-events-none fixed top-3 right-[432px] left-3 z-50">
          <div className="pointer-events-auto inline-flex items-center gap-2 rounded-md border bg-background/95 px-3 py-2 text-xs shadow-sm">
            <MapPin className="size-3.5" />
            {selection ? (
              <span>
                Passenger {selection.passengerId} selected — click the destination (Esc cancels)
              </span>
            ) : (
              <span>Click a passenger on the map (Esc cancels)</span>
            )}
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
          </div>
        </div>
      )}

      {selection?.phase === 'confirm' && selection.dest && (
        <Card className="border-primary gap-3 py-4">
          <CardHeader className="px-4">
            <CardTitle className="text-sm">Confirm ride</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-2 px-4 text-xs">
            <span>Passenger {selection.passengerId}</span>
            <span>Straight-line distance: {Math.round(selection.distanceM ?? 0)} m</span>
            {defaultMode === 'manual' && (
              <span className="text-muted-foreground">
                Manual mode is applied right after creation (new rides start in auto).
              </span>
            )}
            <div className="flex items-center gap-2 pt-1">
              <Button size="sm" disabled={submitting} onClick={() => void submit()}>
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
          </CardContent>
        </Card>
      )}
    </>
  )
}