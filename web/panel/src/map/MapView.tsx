import { useEffect, useRef } from 'react'
import 'maplibre-gl/dist/maplibre-gl.css'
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
      const maplibregl = await import('maplibre-gl')
      if (disposed || !containerRef.current) return
      map = new maplibregl.Map({
        container: containerRef.current,
        style: OSM_STYLE,
        center: RIO_CENTER,
        zoom: 12,
        maxBounds: MAP_MAX_BOUNDS,
        attributionControl: { compact: false },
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
    <div style={{ position: 'relative', width: '100%', height: '100%' }}>
      <div ref={containerRef} style={{ width: '100%', height: '100%' }} />
      <div
        aria-label="Legenda"
        style={{
          position: 'absolute',
          left: 12,
          bottom: 12,
          background: 'rgba(255,255,255,0.92)',
          borderRadius: 6,
          padding: '8px 10px',
          fontSize: 12,
          lineHeight: 1.6,
          boxShadow: '0 1px 4px rgba(0,0,0,0.2)',
        }}
      >
        <div>🟢 livre · 🟠 oferta · 🔉 indo ao pickup</div>
        <div>🟣 em corrida · ⚪ offline · 🔵 passageiro</div>
        <div>🔴 solicitando · 🟣 passageiro a bordo</div>
      </div>
    </div>
  )
}