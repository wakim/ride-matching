import { useMemo } from 'react'
import { Plus } from 'lucide-react'
import { Button } from '~/components/ui/button'
import { Separator } from '~/components/ui/separator'
import { usePanelStore } from '~/lib/store'
import { MapOverlay } from './map-overlay'
import { RequestRide } from './request-ride'
import { RideRow } from './ride-row'
import { useRidesFeatureStore } from './store'

/** Rides tab: default mode, request button, active rides and recent finishes. */
export function RidesTab() {
  const rides = usePanelStore((state) => state.rides)
  const finished = usePanelStore((state) => state.finished)
  const startRequesting = useRidesFeatureStore((state) => state.startRequesting)
  const defaultMode = useRidesFeatureStore((state) => state.defaultMode)
  const setDefaultMode = useRidesFeatureStore((state) => state.setDefaultMode)

  const active = useMemo(
    () =>
      Object.values(rides).sort(
        (a, b) => Date.parse(b.created_at) - Date.parse(a.created_at),
      ),
    [rides],
  )

  return (
    <div className="flex flex-col gap-3">
      <MapOverlay />
      <RequestRide />

      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-1">
          <span className="text-xs text-muted-foreground">Default mode:</span>
          {(['auto', 'manual'] as const).map((mode) => (
            <Button
              key={mode}
              size="xs"
              variant={defaultMode === mode ? 'secondary' : 'ghost'}
              onClick={() => setDefaultMode(mode)}
            >
              {mode}
            </Button>
          ))}
        </div>
        <Button size="sm" onClick={startRequesting}>
          <Plus /> Request ride
        </Button>
      </div>

      <div className="flex flex-col gap-2">
        <h2 className="text-sm font-semibold">Active ({active.length})</h2>
        {active.length === 0 ? (
          <p className="rounded-md border border-dashed px-3 py-4 text-center text-xs text-muted-foreground">
            No active rides.
          </p>
        ) : (
          active.map((ride) => <RideRow key={ride.id} ride={ride} />)
        )}
      </div>

      {finished.length > 0 && (
        <>
          <Separator />
          <div className="flex flex-col gap-2">
            <h2 className="text-sm font-semibold">Finished</h2>
            {finished.map((ride) => (
              <RideRow key={ride.id} ride={ride} finished />
            ))}
          </div>
        </>
      )}
    </div>
  )
}