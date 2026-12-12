import { useEffect, useRef, useState } from 'react'
import 'maplibre-gl/dist/maplibre-gl.css'
// MapLibre v6 runs tiles in a worker it resolves next to its own chunk at runtime;
// Vite does not emit that file, so import it as a worker asset and set it below.
import maplibreWorkerUrl from 'maplibre-gl/dist/maplibre-gl-worker.mjs?worker&url'
import type { GeoJSONSource, Map as MapLibreMap, MapLayerMouseEvent, Popup } from 'maplibre-gl'
import { clampBBox, MAP_MAX_BOUNDS, RIO_CENTER } from '~/lib/geo'
import { useGatewayClient } from '~/lib/gateway-provider'
import { useRidesFeatureStore } from '~/features/rides/store'
import { usePanelStore } from '~/lib/store'
import {
  addEntityLayers,
  buildEntities,
  ENTITY_LAYER_IDS,
  ENTITY_SOURCE_ID,
  type EntityProperties,
} from './layers'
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

  useEffect(() => {
    if (!containerRef.current) return
    let disposed = false
    let map: MapLibreMap | null = null
    let frame = 0
    let viewportTimer: ReturnType<typeof setTimeout> | undefined
    let popup: Popup | null = null
    let highlightedDriver: number | null = null
    // Assigned once maplibre-gl is loaded; a no-op before that.
    let syncDriverPopup: (force?: boolean) => void = () => {}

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
        const source = map.getSource(ENTITY_SOURCE_ID) as GeoJSONSource | undefined
        source?.setData(buildEntities(usePanelStore.getState()))
        syncDriverHighlight(true)
        syncDriverPopup(true)
      })

      const entityClick = (event: MapLayerMouseEvent) => {
        const feature = event.features?.[0] as
          | { properties: EntityProperties; geometry: { coordinates: [number, number] } }
          | undefined
        if (!feature) return
        const props = feature.properties
        emitEntityClick({
          id: props.id,
          kind: props.kind,
          num: props.num,
          lngLat: { lng: feature.geometry.coordinates[0], lat: feature.geometry.coordinates[1] },
        })
      }
      for (const layer of ENTITY_LAYER_IDS) map.on('click', layer, entityClick)
      map.on('click', (event) => {
        const features = (event as MapLayerMouseEvent).features as
          | Array<{ layer?: { id?: string } }>
          | undefined
        if (features?.some((feature) => ENTITY_LAYER_IDS.includes(feature.layer?.id ?? ''))) return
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
        const next = useRidesFeatureStore.getState().highlightedDriverId
        if (!force && next === popupDriverId) return
        const changed = next !== popupDriverId
        popupDriverId = next
        if (next === null) {
          if (popupPinned) hidePopup()
          return
        }
        // On position refreshes only follow a popup that is still pinned: a
        // hover popup (or one dismissed by mouseleave) must not be resurrected.
        if (!changed && !popupPinned) return
        const id = `driver:${next}`
        if (!changed && popupEntityId !== null && popupEntityId !== id) return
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

      for (const layer of ENTITY_LAYER_IDS) {
        map.on('mouseenter', layer, () => {
          if (map) map.getCanvas().style.cursor = 'pointer'
        })
        map.on('mousemove', layer, (event) => {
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
      })
    })

    return () => {
      disposed = true
      unsubscribe()
      unsubscribeHighlight()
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
      <div
        aria-label="Legenda"
        className="absolute bottom-3 left-3 rounded-md border bg-background/90 px-3 py-2 text-xs leading-relaxed shadow-sm"
      >
        <div className="font-medium">Carro</div>
        <div>🟢 livre · 🟠 oferta · 🔵 ao pickup · 🟣 em corrida · ⚪ offline</div>
        <div className="mt-1 font-medium">Passageiro</div>
        <div>🔵 disponível · 🔴 solicitando · 🟣 a bordo</div>
      </div>
    </div>
  )
}