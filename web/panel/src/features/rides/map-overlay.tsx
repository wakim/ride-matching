import { useCallback, useEffect } from 'react'
import type { LayerSpecification, Map as MapLibreMap } from 'maplibre-gl'
import type { LatLng } from '~/lib/contracts'
import { toLngLat } from '~/lib/geo'
import { useMapInstance } from '~/map/map-context'
import { usePanelStore } from '~/lib/store'
import { useRidesFeatureStore } from './store'

const SOURCE_ID = 'ride-overlay'
const LINE_LAYER_ID = 'ride-overlay-line'
const PICKUP_LAYER_ID = 'ride-overlay-pickup'
const DEST_LAYER_ID = 'ride-overlay-dest'
const LABEL_LAYER_ID = 'ride-overlay-labels'

interface OverlayFeature {
  type: 'Feature'
  geometry:
    | { type: 'Point'; coordinates: [number, number] }
    | { type: 'LineString'; coordinates: [number, number][] }
  properties: { kind: 'pickup' | 'dest' | 'line'; label: string }
}

interface OverlayCollection {
  type: 'FeatureCollection'
  features: OverlayFeature[]
}

/** Pure: pickup (P), destination (D) and the dashed straight line between them. */
export function buildOverlay(ride: { pickup: LatLng; dest: LatLng } | null): OverlayCollection {
  if (!ride) return { type: 'FeatureCollection', features: [] }
  return {
    type: 'FeatureCollection',
    features: [
      {
        type: 'Feature',
        geometry: {
          type: 'LineString',
          coordinates: [toLngLat(ride.pickup), toLngLat(ride.dest)],
        },
        properties: { kind: 'line', label: '' },
      },
      {
        type: 'Feature',
        geometry: { type: 'Point', coordinates: toLngLat(ride.pickup) },
        properties: { kind: 'pickup', label: 'P' },
      },
      {
        type: 'Feature',
        geometry: { type: 'Point', coordinates: toLngLat(ride.dest) },
        properties: { kind: 'dest', label: 'D' },
      },
    ],
  }
}

const lineLayer: LayerSpecification = {
  id: LINE_LAYER_ID,
  type: 'line',
  source: SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'line'] as never,
  paint: { 'line-color': '#6b7280', 'line-width': 2, 'line-dasharray': [2, 2] },
}

const pickupLayer: LayerSpecification = {
  id: PICKUP_LAYER_ID,
  type: 'circle',
  source: SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'pickup'] as never,
  paint: {
    'circle-color': '#16a34a',
    'circle-radius': 11,
    'circle-stroke-color': '#ffffff',
    'circle-stroke-width': 2,
  },
}

const destLayer: LayerSpecification = {
  id: DEST_LAYER_ID,
  type: 'circle',
  source: SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'dest'] as never,
  paint: {
    'circle-color': '#ef4444',
    'circle-radius': 11,
    'circle-stroke-color': '#ffffff',
    'circle-stroke-width': 2,
  },
}

const labelLayer: LayerSpecification = {
  id: LABEL_LAYER_ID,
  type: 'symbol',
  source: SOURCE_ID,
  filter: ['!=', ['get', 'kind'], 'line'] as never,
  layout: {
    'text-field': ['get', 'label'] as never,
    'text-size': 13,
    'text-allow-overlap': true,
  },
  paint: { 'text-color': '#ffffff', 'text-halo-color': '#111827', 'text-halo-width': 1 },
}

function installLayers(map: MapLibreMap): boolean {
  if (!map.isStyleLoaded()) return false
  if (!map.getSource(SOURCE_ID)) {
    map.addSource(SOURCE_ID, {
      type: 'geojson',
      data: buildOverlay(null) as never,
    })
  }
  for (const layer of [lineLayer, pickupLayer, destLayer, labelLayer]) {
    if (!map.getLayer(layer.id)) map.addLayer(layer)
  }
  return true
}

/** Draws the highlighted ride's pickup/destination and fits the map to them. */
export function MapOverlay() {
  const map = useMapInstance()
  const rideId = useRidesFeatureStore((state) => state.highlightedRideId)
  const ride = usePanelStore((state) =>
    rideId ? (state.rides[rideId] ?? state.finished.find((r) => r.id === rideId)) : undefined,
  )
  const pickup = ride?.pickup
  const dest = ride?.dest

  useEffect(() => {
    if (!map) return
    let cancelled = false
    const update = () => {
      if (cancelled || !installLayers(map)) return
      const source = map.getSource(SOURCE_ID)
      if (source && 'setData' in source) {
        ;(source as { setData: (data: unknown) => void }).setData(buildOverlay(ride ?? null))
      }
    }
    if (map.isStyleLoaded()) update()
    else map.once('load', update)
    return () => {
      cancelled = true
      map.off('load', update)
    }
  }, [map, ride, pickup?.lat, pickup?.lng, dest?.lat, dest?.lng])

  useEffect(() => {
    if (!map || !ride) return
    const a = toLngLat(ride.pickup)
    const b = toLngLat(ride.dest)
    const bounds: [[number, number], [number, number]] = [
      [Math.min(a[0], b[0]), Math.min(a[1], b[1])],
      [Math.max(a[0], b[0]), Math.max(a[1], b[1])],
    ]
    map.fitBounds(bounds, { padding: 90, maxZoom: 14, duration: 500 })
    // Re-center only when the highlighted ride changes, not on every event.
  }, [map, rideId]) // eslint-disable-line react-hooks/exhaustive-deps

  return null
}

/** Centers the map on a gateway entity (used by the "Driver 42" link). */
export function useFocusEntity(): (entityId: string) => void {
  const map = useMapInstance()
  return useCallback(
    (entityId: string) => {
      if (!map) return
      const position = usePanelStore.getState().positions[entityId]
      if (!position) return
      const center: [number, number] = [position.lng, position.lat]
      map.easeTo({ center, zoom: 14, duration: 400 })
    },
    [map],
  )
}