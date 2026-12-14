import { useEffect, useRef, useState } from 'react'
import { LocateFixed, X } from 'lucide-react'
import 'maplibre-gl/dist/maplibre-gl.css'
// MapLibre v6 runs tiles in a worker it resolves next to its own chunk at runtime;
// Vite does not emit that file, so import it as a worker asset and set it below.
import maplibreWorkerUrl from 'maplibre-gl/dist/maplibre-gl-worker.mjs?worker&url'
import type { GeoJSONSource, Map as MapLibreMap, MapLayerMouseEvent, Popup } from 'maplibre-gl'
import { Button } from '~/components/ui/button'
import { clampBBox, MAP_MAX_BOUNDS, RIO_CENTER } from '~/lib/geo'
import { useGatewayClient } from '~/lib/gateway-provider'
import { hydrateRide } from '~/lib/reconcile'
import { useRidesFeatureStore } from '~/features/rides/store'
import { usePanelStore } from '~/lib/store'
import { formatDistance, formatDuration } from '~/lib/route'
import { getRide } from '~/server/functions'
import {
  addEntityLayers,
  applyEntityScale,
  buildEntities,
  ENTITY_LAYER_IDS,
  ENTITY_SOURCE_ID,
  type EntityProperties,
} from './layers'
import {
  ENTITY_SCALE_MAX,
  ENTITY_SCALE_MIN,
  ENTITY_SCALE_STEP,
  hydrateEntityScale,
  useEntityScale,
} from './entity-scale'
import { useMapContext } from './map-context'
import { OSM_STYLE } from './style'

const DRIVER_STATUS_LABEL: Record<string, string> = {
  AVAILABLE: 'Livre',
  OFFERED: 'Com oferta',
  ON_TRIP: 'Em corrida',
  OFFLINE: 'Offline',
}

function statusLabel(properties: EntityProperties): string {
  if (properties.kind === 'driver') {
    const base = DRIVER_STATUS_LABEL[properties.status] ?? properties.status
    if (properties.phase === 'pickup') return `${base} · indo ao pickup`
    if (properties.phase === 'trip') return `${base} · com passageiro`
    return base
  }
  if (properties.phase === 'trip') return 'A bordo'
  if (properties.status === 'REQUESTED') return 'Solicitando corrida'
  return 'Disponível'
}

function popupContent(properties: EntityProperties, lngLat: { lat: number; lng: number }): HTMLElement {
  const container = document.createElement('div')
  const title = document.createElement('strong')
  title.textContent = `${properties.kind === 'driver' ? 'Carro' : 'Passageiro'} ${properties.num}`
  const detail = document.createElement('div')
  const speed = properties.speed_kmh >= 0.5 ? ` · ${Math.round(properties.speed_kmh)} km/h` : ''
  detail.textContent = `${statusLabel(properties)}${speed}`
  const coords = document.createElement('small')
  const heading =
    properties.kind === 'driver' && properties.speed_kmh >= 0.5
      ? ` · rumo ${Math.round(properties.heading)}°`
      : ''
  coords.textContent = `${lngLat.lat.toFixed(5)}, ${lngLat.lng.toFixed(5)}${heading}`
  container.append(title, detail, coords)
  return container
}

/** MapLibre map, loaded only on the client; positions update the source outside React. */
export function MapView() {
  const containerRef = useRef<HTMLDivElement>(null)
  const [error, setError] = useState<string | null>(null)
  const { setMap, emitEntityClick, emitMapClick } = useMapContext()
  const gateway = useGatewayClient()
  const followDriverId = useRidesFeatureStore((state) => state.followDriverId)
  const focusedCar = useRidesFeatureStore((state) => state.focusedCar)
  const focusedCarPhase = usePanelStore((state) =>
    focusedCar ? state.positions[`driver:${focusedCar.driverId}`]?.phase : undefined,
  )
  const stopFollowingFromButton = useRidesFeatureStore((state) => state.stopFollowing)
  const toggleFollowDriver = useRidesFeatureStore((state) => state.toggleFollowDriver)
  const clearCarFocus = useRidesFeatureStore((state) => state.clearCarFocus)
  const entityScale = useEntityScale((state) => state.scale)
  const setEntityScale = useEntityScale((state) => state.setScale)

  // The persisted value is restored after hydration, so the SSR markup and
  // the first client render always agree (scale 1).
  useEffect(() => {
    hydrateEntityScale()
  }, [])

  useEffect(() => {
    if (!containerRef.current) return
    let disposed = false
    let map: MapLibreMap | null = null
    let frame = 0
    let viewportTimer: ReturnType<typeof setTimeout> | undefined
    let popup: Popup | null = null
    let highlightedDriver: number | null = null
    let followedDriver: number | null = null
    let followedCenter: [number, number] | null = null
    // Assigned once maplibre-gl is loaded; a no-op before that.
    let syncDriverPopup: (force?: boolean) => void = () => {}
    let syncFollowCamera: () => void = () => {}
    // One DOM click reaches every entity layer under the pointer; only the
    // first delegate may act on it (otherwise a follow toggle would flip N times).
    // The plain map-click handler also checks it, so an entity click never
    // doubles as a map click. Keyed by the DOM event, which every delegate shares.
    const handledEntityClicks = new WeakSet<Event>()

    // Feature-state survives setData for the same feature id, but re-apply it
    // after every refresh so the highlight is never lost.
    const syncDriverHighlight = (force = false) => {
      if (!map || !map.getSource(ENTITY_SOURCE_ID)) return
      const next = useRidesFeatureStore.getState().highlightedDriverId
      if (!force && next === highlightedDriver) return
      if (highlightedDriver !== null && highlightedDriver !== next) {
        map.removeFeatureState({ source: ENTITY_SOURCE_ID, id: `driver:${highlightedDriver}` })
      }
      highlightedDriver = next
      if (next !== null) {
        map.setFeatureState({ source: ENTITY_SOURCE_ID, id: `driver:${next}` }, { highlighted: true })
      }
    }

    void (async () => {
      let maplibregl: typeof import('maplibre-gl')
      try {
        maplibregl = await import('maplibre-gl')
      } catch (err) {
        console.error('map: failed to load maplibre-gl', err)
        if (!disposed) setError(err instanceof Error ? err.message : String(err))
        return
      }
      if (disposed || !containerRef.current) return
      maplibregl.setWorkerUrl(maplibreWorkerUrl)
      map = new maplibregl.Map({
        container: containerRef.current,
        style: OSM_STYLE,
        center: RIO_CENTER,
        zoom: 12,
        maxBounds: MAP_MAX_BOUNDS,
        attributionControl: { compact: false },
      })
      map.on('error', (event) => {
        const message = event.error?.message ?? String(event.error ?? 'unknown map error')
        console.error('map: error', message)
        if (!disposed) setError(message)
      })
      map.addControl(new maplibregl.NavigationControl(), 'top-left')
      map.on('load', () => {
        if (disposed || !map) return
        addEntityLayers(map)
        applyEntityScale(map, useEntityScale.getState().scale)
        const source = map.getSource(ENTITY_SOURCE_ID) as GeoJSONSource | undefined
        source?.setData(buildEntities(usePanelStore.getState()))
        syncDriverHighlight(true)
        syncDriverPopup(true)
        syncFollowCamera()
      })

      const entityClick = (event: MapLayerMouseEvent) => {
        const domEvent = event.originalEvent
        if (domEvent && handledEntityClicks.has(domEvent)) return
        const feature = event.features?.[0] as
          | { properties: EntityProperties; geometry: { coordinates: [number, number] } }
          | undefined
        if (!feature) return
        if (domEvent) handledEntityClicks.add(domEvent)
        const props = feature.properties
        emitEntityClick({
          id: props.id,
          kind: props.kind,
          num: props.num,
          lngLat: { lng: feature.geometry.coordinates[0], lat: feature.geometry.coordinates[1] },
        })
        if (props.kind !== 'driver') return
        const rides = useRidesFeatureStore.getState()
        if (rides.requesting || rides.selection) return
        const phase =
          props.phase === 'pickup' || props.phase === 'trip' ? props.phase : undefined
        const rideId = props.ride_id
        if (!rideId || !phase) {
          // Not on a ride: plain follow (or stop when it is the current one).
          const wasFollowing = rides.followDriverId === props.num
          rides.clearCarFocus()
          if (!wasFollowing) rides.toggleFollowDriver(props.num)
          return
        }
        if (rides.focusedCar?.driverId === props.num && rides.focusedCar.rideId === rideId) {
          rides.clearCarFocus()
          return
        }
        const panel = usePanelStore.getState()
        const ride = panel.rides[rideId] ?? panel.finished.find((item) => item.id === rideId)
        if (ride) {
          rides.focusCar(props.num, rideId, phase)
          return
        }
        // The ride event may not have arrived yet: follow now, focus after the fetch.
        if (rides.followDriverId !== props.num) rides.toggleFollowDriver(props.num)
        void getRide({ data: { id: rideId } }).then((result) => {
          if (!result.ok) return
          usePanelStore.setState((state) => hydrateRide(state, result.data))
          const current = useRidesFeatureStore.getState()
          if (current.followDriverId === props.num && current.focusedCar === null) {
            current.focusCar(props.num, rideId, phase)
          }
        })
      }
      for (const layer of ENTITY_LAYER_IDS) map.on('click', layer, entityClick)
      map.on('click', (event) => {
        if (event.originalEvent && handledEntityClicks.has(event.originalEvent)) return
        const features = (event as MapLayerMouseEvent).features as
          | Array<{ layer?: { id?: string } }>
          | undefined
        if (features?.some((feature) => ENTITY_LAYER_IDS.includes(feature.layer?.id ?? ''))) return
        if (useRidesFeatureStore.getState().focusedCar !== null) {
          useRidesFeatureStore.getState().clearCarFocus()
        } else if (useRidesFeatureStore.getState().followDriverId !== null) {
          useRidesFeatureStore.getState().stopFollowing()
        }
        emitMapClick({ lng: event.lngLat.lng, lat: event.lngLat.lat })
      })

      let popupEntityId: string | null = null
      // A pinned popup (opened from an offer card) survives mouseleave and
      // follows the highlighted driver until the highlight clears.
      let popupPinned = false
      let popupDriverId: number | null = null
      const hidePopup = () => {
        popup?.remove()
        popup = null
        popupEntityId = null
        popupPinned = false
      }
      const showPopup = (
        props: EntityProperties,
        lngLat: { lng: number; lat: number },
        pinned = false,
      ) => {
        if (!map) return
        popupPinned = pinned
        if (popup && popupEntityId === props.id) {
          popup.setLngLat([lngLat.lng, lngLat.lat])
          return
        }
        popup?.remove()
        popupEntityId = props.id
        popup = new maplibregl.Popup({ closeButton: false, offset: 12 })
          .setLngLat([lngLat.lng, lngLat.lat])
          .setDOMContent(popupContent(props, lngLat))
          .addTo(map)
      }

      // Shows (and keeps following) the popup of the driver highlighted from an
      // offer card. A plain hover popup is never stolen back.
      syncDriverPopup = (force = false) => {
        const rides = useRidesFeatureStore.getState()
        const next = rides.highlightedDriverId
        // While the driver is followed its popup belongs to the car: keep it
        // alive on every refresh, even if a hover replaced or dismissed it.
        const following = next !== null && rides.followDriverId === next
        if (!force && next === popupDriverId && !following) return
        const changed = next !== popupDriverId
        popupDriverId = next
        if (next === null) {
          if (popupPinned) hidePopup()
          return
        }
        // On position refreshes only follow a popup that is still pinned: a
        // hover popup (or one dismissed by mouseleave) must not be resurrected.
        if (!changed && !popupPinned && !following) return
        const id = `driver:${next}`
        if (!changed && popupEntityId !== null && popupEntityId !== id && !following) return
        const feature = buildEntities(usePanelStore.getState()).features.find(
          (item) => item.id === id,
        )
        if (!feature) return
        showPopup(
          feature.properties,
          { lng: feature.geometry.coordinates[0], lat: feature.geometry.coordinates[1] },
          true,
        )
      }

      // Keeps the followed driver centered: one ease per position push, short
      // enough to finish before the next push so `moveend` still refreshes the
      // gateway viewport. The first ease also zooms to label level.
      syncFollowCamera = () => {
        if (!map) return
        const followId = useRidesFeatureStore.getState().followDriverId
        if (followId === null) {
          if (followedDriver !== null) {
            followedDriver = null
            followedCenter = null
            map.stop()
          }
          return
        }
        const position = usePanelStore.getState().positions[`driver:${followId}`]
        if (!position) {
          useRidesFeatureStore.getState().stopFollowing()
          return
        }
        const center: [number, number] = [position.lng, position.lat]
        const unchanged =
          followedDriver === followId &&
          followedCenter?.[0] === center[0] &&
          followedCenter?.[1] === center[1]
        if (unchanged) return
        const started = followedDriver !== followId
        followedDriver = followId
        followedCenter = center
        map.easeTo({
          center,
          ...(started ? { zoom: Math.max(map.getZoom(), 15) } : {}),
          duration: started ? 500 : 900,
          easing: (t) => t,
        })
      }

      // The user takes the camera back: drag is always theirs; zoom/rotate/pitch
      // also fire for our own eases, so only react when an originalEvent exists.
      const stopFromGesture = () => {
        if (useRidesFeatureStore.getState().followDriverId !== null) {
          useRidesFeatureStore.getState().stopFollowing()
        }
      }
      map.on('dragstart', stopFromGesture)
      map.on('zoomstart', (event) => {
        if (event.originalEvent) stopFromGesture()
      })
      map.on('rotatestart', (event) => {
        if (event.originalEvent) stopFromGesture()
      })
      map.on('pitchstart', (event) => {
        if (event.originalEvent) stopFromGesture()
      })

      for (const layer of ENTITY_LAYER_IDS) {
        map.on('mouseenter', layer, () => {
          if (map) map.getCanvas().style.cursor = 'pointer'
        })
        map.on('mousemove', layer, (event) => {
          // While following, the pinned popup belongs to the followed car: a
          // hover must not replace it (the replacement would be unpinned and
          // vanish on mouseleave).
          if (useRidesFeatureStore.getState().followDriverId !== null) return
          const feature = event.features?.[0] as
            | { properties: EntityProperties; geometry: { coordinates: [number, number] } }
            | undefined
          if (!feature) return
          showPopup(feature.properties, {
            lng: feature.geometry.coordinates[0],
            lat: feature.geometry.coordinates[1],
          })
        })
        map.on('mouseleave', layer, () => {
          if (map) map.getCanvas().style.cursor = ''
          if (!popupPinned) hidePopup()
        })
      }

      map.on('moveend', () => {
        clearTimeout(viewportTimer)
        viewportTimer = setTimeout(() => {
          if (!map) return
          const bounds = map.getBounds()
          const bbox = clampBBox([
            bounds.getWest(),
            bounds.getSouth(),
            bounds.getEast(),
            bounds.getNorth(),
          ])
          usePanelStore.getState().setViewport(bbox)
          gateway?.sendViewport()
        }, 300)
      })

      setMap(map)
    })()

    const unsubscribeHighlight = useRidesFeatureStore.subscribe(() => {
      syncDriverHighlight()
      syncDriverPopup()
      syncFollowCamera()
    })

    const unsubscribeScale = useEntityScale.subscribe((state) => {
      if (map) applyEntityScale(map, state.scale)
    })

    const unsubscribe = usePanelStore.subscribe((state, previous) => {
      if (
        state.positions === previous.positions &&
        state.driverStatus === previous.driverStatus &&
        state.rides === previous.rides
      ) return
      if (frame || !map?.isStyleLoaded()) return
      frame = requestAnimationFrame(() => {
        frame = 0
        const source = map?.getSource(ENTITY_SOURCE_ID) as GeoJSONSource | undefined
        source?.setData(buildEntities(usePanelStore.getState()))
        syncDriverHighlight(true)
        syncDriverPopup(true)
        syncFollowCamera()
      })
    })

    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') useRidesFeatureStore.getState().clearCarFocus()
    }
    window.addEventListener('keydown', onKeyDown)

    return () => {
      disposed = true
      window.removeEventListener('keydown', onKeyDown)
      unsubscribe()
      unsubscribeHighlight()
      unsubscribeScale()
      clearTimeout(viewportTimer)
      if (frame) cancelAnimationFrame(frame)
      popup?.remove()
      setMap(null)
      map?.remove()
    }
  }, [gateway, setMap, emitEntityClick, emitMapClick])

  return (
    <div className="relative h-full w-full">
      <div ref={containerRef} className="h-full w-full" />
      {error && (
        <div className="absolute top-3 right-3 max-w-[60%] rounded-md border border-destructive bg-background/95 px-3 py-2 text-xs break-words text-destructive shadow-sm">
          Map error: {error}
        </div>
      )}
      {(focusedCar !== null || followDriverId !== null) && (
        <div className="absolute top-3 left-1/2 flex -translate-x-1/2 items-center gap-2 rounded-md border bg-background/90 px-3 py-1.5 text-xs shadow-sm">
          {focusedCar ? (
            <>
              <span title={focusedCar.routeError}>
                Driver {focusedCar.driverId} →{' '}
                {(focusedCarPhase ?? focusedCar.phase) === 'trip' ? 'destination' : 'pickup'}
                {focusedCar.carRoute
                  ? ` · ${formatDistance(focusedCar.carRoute.distanceM)} · ${formatDuration(focusedCar.carRoute.durationS)}`
                  : ' · calculating route…'}
                {focusedCar.routeError ? ' · route unavailable' : ''}
              </span>
              <Button
                size="xs"
                variant="secondary"
                title={followDriverId === focusedCar.driverId ? 'Stop following' : 'Follow the car'}
                onClick={() => toggleFollowDriver(focusedCar.driverId)}
              >
                <LocateFixed />
              </Button>
              <Button size="xs" variant="secondary" title="Close" onClick={clearCarFocus}>
                <X />
              </Button>
            </>
          ) : (
            <>
              <span>Following driver {followDriverId}</span>
              <Button size="xs" variant="secondary" onClick={stopFollowingFromButton}>
                <X /> Stop
              </Button>
            </>
          )}
        </div>
      )}
      <div
        aria-label="Legenda"
        className="absolute bottom-3 left-3 rounded-md border bg-background/90 px-3 py-2 text-xs leading-relaxed shadow-sm"
      >
        <div className="font-medium">Carro</div>
        <div>🟢 livre · 🟠 oferta · 🔵 ao pickup · 🟣 em corrida · ⚪ offline</div>
        <div className="mt-1 font-medium">Passageiro</div>
        <div>🔵 disponível · 🔴 solicitando · 🟣 a bordo</div>
        <div className="mt-2 flex items-center gap-2 border-t border-border pt-2">
          <span className="font-medium">Tamanho</span>
          <input
            type="range"
            min={ENTITY_SCALE_MIN}
            max={ENTITY_SCALE_MAX}
            step={ENTITY_SCALE_STEP}
            value={entityScale}
            onChange={(event) => setEntityScale(Number(event.target.value))}
            aria-label="Tamanho dos carros e passageiros"
            className="h-1.5 w-28 cursor-pointer appearance-none rounded-full bg-muted accent-primary"
          />
          <span className="w-8 text-right tabular-nums">{entityScale.toFixed(1)}×</span>
        </div>
      </div>
    </div>
  )
}