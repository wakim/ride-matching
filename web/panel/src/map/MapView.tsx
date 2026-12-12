import { useEffect, useRef, useState } from 'react'
import 'maplibre-gl/dist/maplibre-gl.css'
// MapLibre v6 runs tiles in a worker it resolves next to its own chunk at runtime;
// Vite does not emit that file, so import it as a worker asset and set it below.
import maplibreWorkerUrl from 'maplibre-gl/dist/maplibre-gl-worker.mjs?worker&url'
import type { GeoJSONSource, Map as MapLibreMap, MapLayerMouseEvent, Popup } from 'maplibre-gl'
import { clampBBox, MAP_MAX_BOUNDS, RIO_CENTER } from '~/lib/geo'
import { useGatewayClient } from '~/lib/gateway-provider'
import { usePanelStore } from '~/lib/store'
import {
  addEntityLayers,
  buildEntities,
  DRIVERS_LAYER_ID,
  ENTITY_SOURCE_ID,
  PASSENGERS_LAYER_ID,
  type EntityProperties,
} from './layers'
import { useMapContext } from './map-context'
import { OSM_STYLE } from './style'

function popupContent(properties: EntityProperties, lngLat: { lat: number; lng: number }): HTMLElement {
  const container = document.createElement('div')
  const title = document.createElement('strong')
  title.textContent = `${properties.kind === 'driver' ? 'Carro' : 'Passageiro'} ${properties.num}`
  const detail = document.createElement('div')
  detail.textContent = `${properties.status} · ${Math.round(properties.speed_kmh)} km/h`
  const coords = document.createElement('small')
  coords.textContent = `${lngLat.lat.toFixed(5)}, ${lngLat.lng.toFixed(5)}`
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
      map.on('click', DRIVERS_LAYER_ID, entityClick)
      map.on('click', PASSENGERS_LAYER_ID, entityClick)
      map.on('click', (event) => {
        const features = (event as MapLayerMouseEvent).features as
          | Array<{ layer?: { id?: string } }>
          | undefined
        if (features?.some((feature) =>
          feature.layer?.id === DRIVERS_LAYER_ID || feature.layer?.id === PASSENGERS_LAYER_ID,
        )) return
        emitMapClick({ lng: event.lngLat.lng, lat: event.lngLat.lat })
      })

      for (const layer of [DRIVERS_LAYER_ID, PASSENGERS_LAYER_ID]) {
        map.on('mouseenter', layer, () => {
          if (map) map.getCanvas().style.cursor = 'pointer'
        })
        map.on('mousemove', layer, (event) => {
          if (!map) return
          const feature = event.features?.[0] as
            | { properties: EntityProperties; geometry: { coordinates: [number, number] } }
            | undefined
          if (!feature) return
          const props = feature.properties
          const lngLat = {
            lng: feature.geometry.coordinates[0],
            lat: feature.geometry.coordinates[1],
          }
          popup?.remove()
          popup = new maplibregl.Popup({ closeButton: false, offset: 12 })
            .setLngLat([lngLat.lng, lngLat.lat])
            .setDOMContent(popupContent(props, lngLat))
            .addTo(map)
        })
        map.on('mouseleave', layer, () => {
          if (map) map.getCanvas().style.cursor = ''
          popup?.remove()
          popup = null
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
      })
    })

    return () => {
      disposed = true
      unsubscribe()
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
        <div>🟢 livre · 🟠 oferta · 🔉 indo ao pickup</div>
        <div>🟣 em corrida · ⚪ offline · 🔵 passageiro</div>
        <div>🔴 solicitando · 🟣 passageiro a bordo</div>
      </div>
    </div>
  )
}