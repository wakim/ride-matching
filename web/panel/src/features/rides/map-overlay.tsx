import { useCallback, useEffect, useMemo } from 'react'
import type { LayerSpecification, Map as MapLibreMap } from 'maplibre-gl'
import type { LatLng } from '~/lib/contracts'
import { parseEntityId, toLngLat } from '~/lib/geo'
import { useMapInstance } from '~/map/map-context'
import { usePanelStore } from '~/lib/store'
import { useRidesFeatureStore } from './store'

const SOURCE_ID = 'ride-overlay'
const LINE_LAYER_ID = 'ride-overlay-line'
const ROUTE_LAYER_ID = 'ride-overlay-route'
const PICKUP_LAYER_ID = 'ride-overlay-pickup'
const DEST_LAYER_ID = 'ride-overlay-dest'
const LABEL_LAYER_ID = 'ride-overlay-labels'

/** What the overlay draws: a request selection (dest optional) or a highlighted ride. */
export interface OverlayTarget {
  pickup: LatLng
  dest?: LatLng
  /** OSRM geometry in [lng, lat]; when absent a straight dashed line is drawn. */
  route?: [number, number][]
}

interface OverlayFeature {
  type: 'Feature'
  geometry:
    | { type: 'Point'; coordinates: [number, number] }
    | { type: 'LineString'; coordinates: [number, number][] }
  properties: { kind: 'pickup' | 'dest' | 'line' | 'route'; label: string }
}

interface OverlayCollection {
  type: 'FeatureCollection'
  features: OverlayFeature[]
}

/** Pure: pickup (P), destination (D) and the road route (or a dashed straight line). */
export function buildOverlay(target: OverlayTarget | null): OverlayCollection {
  if (!target) return { type: 'FeatureCollection', features: [] }
  const features: OverlayFeature[] = []
  if (target.dest) {
    const route = target.route && target.route.length > 1 ? target.route : null
    features.push({
      type: 'Feature',
      geometry: {
        type: 'LineString',
        coordinates: route ?? [toLngLat(target.pickup), toLngLat(target.dest)],
      },
      properties: { kind: route ? 'route' : 'line', label: '' },
    })
  }
  features.push({
    type: 'Feature',
    geometry: { type: 'Point', coordinates: toLngLat(target.pickup) },
    properties: { kind: 'pickup', label: 'P' },
  })
  if (target.dest) {
    features.push({
      type: 'Feature',
      geometry: { type: 'Point', coordinates: toLngLat(target.dest) },
      properties: { kind: 'dest', label: 'D' },
    })
  }
  return { type: 'FeatureCollection', features }
}

const lineLayer: LayerSpecification = {
  id: LINE_LAYER_ID,
  type: 'line',
  source: SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'line'] as never,
  paint: { 'line-color': '#6b7280', 'line-width': 2, 'line-dasharray': [2, 2] },
}

const routeLayer: LayerSpecification = {
  id: ROUTE_LAYER_ID,
  type: 'line',
  source: SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'route'] as never,
  layout: { 'line-cap': 'round', 'line-join': 'round' },
  paint: { 'line-color': '#2563eb', 'line-width': 4, 'line-opacity': 0.85 },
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
  filter: ['in', ['get', 'kind'], ['literal', ['pickup', 'dest']]] as never,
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
  for (const layer of [lineLayer, routeLayer, pickupLayer, destLayer, labelLayer]) {
    if (!map.getLayer(layer.id)) map.addLayer(layer)
  }
  return true
}

/** Draws the active selection (or highlighted ride) and fits the map to it. */
export function MapOverlay() {
  const map = useMapInstance()
  const selection = useRidesFeatureStore((state) => state.selection)
  const rideId = useRidesFeatureStore((state) => state.highlightedRideId)
  const ride = usePanelStore((state) =>
    rideId ? (state.rides[rideId] ?? state.finished.find((r) => r.id === rideId)) : undefined,
  )

  const target = useMemo<OverlayTarget | null>(() => {
    if (selection) {
      return {
        pickup: selection.pickup,
        dest: selection.dest,
        route: selection.route?.coordinates,
      }
    }
    if (ride) return { pickup: ride.pickup, dest: ride.dest }
    return null
  }, [selection, ride])

  useEffect(() => {
    if (!map) return
    let cancelled = false
    const update = () => {
      if (cancelled) return
      let source = map.getSource(SOURCE_ID)
      if (!source) {
        // isStyleLoaded() is also false while tiles load, and 'load' fires
        // only once, so a one-shot 'load' listener can miss the update
        // forever. 'idle' fires again whenever the map settles.
        if (!installLayers(map)) {
          map.once('idle', update)
          return
        }
        source = map.getSource(SOURCE_ID)
      }
      if (source && 'setData' in source) {
        ;(source as { setData: (data: unknown) => void }).setData(buildOverlay(target))
      }
    }
    update()
    return () => {
      cancelled = true
      map.off('idle', update)
    }
  }, [map, target])

  // Refit only when the selection target changes, not on every event.
  const selectionKey = selection
    ? `${selection.passengerId}:${selection.dest ? `${selection.dest.lat},${selection.dest.lng}` : 'pickup'}`
    : null
  useEffect(() => {
    if (!map) return
    if (selectionKey && selection) {
      const a = toLngLat(selection.pickup)
      if (!selection.dest) {
        map.easeTo({ center: a, zoom: Math.max(map.getZoom(), 14), duration: 400 })
        return
      }
      const b = toLngLat(selection.dest)
      const bounds: [[number, number], [number, number]] = [
        [Math.min(a[0], b[0]), Math.min(a[1], b[1])],
        [Math.max(a[0], b[0]), Math.max(a[1], b[1])],
      ]
      map.fitBounds(bounds, { padding: 90, maxZoom: 14, duration: 500 })
      return
    }
    if (!ride) return
    const a = toLngLat(ride.pickup)
    const b = toLngLat(ride.dest)
    const bounds: [[number, number], [number, number]] = [
      [Math.min(a[0], b[0]), Math.min(a[1], b[1])],
      [Math.max(a[0], b[0]), Math.max(a[1], b[1])],
    ]
    map.fitBounds(bounds, { padding: 90, maxZoom: 14, duration: 500 })
  }, [map, selectionKey, rideId]) // eslint-disable-line react-hooks/exhaustive-deps

  return null
}

/**
 * Centers the map on a gateway entity and highlights a driver (used by the
 * "Driver 42" button in an offer card). Returns false when the position is not
 * available in the current viewport. At zoom 15+ the entity number labels show,
 * so the highlighted car is identifiable.
 */
export function useFocusEntity(): (entityId: string) => boolean {
  const map = useMapInstance()
  const highlightedDriverId = useRidesFeatureStore((state) => state.highlightedDriverId)
  const highlightDriver = useRidesFeatureStore((state) => state.highlightDriver)
  return useCallback(
    (entityId: string) => {
      if (!map) return false
      const position = usePanelStore.getState().positions[entityId]
      if (!position) return false
      const center: [number, number] = [position.lng, position.lat]
      map.easeTo({ center, zoom: Math.max(map.getZoom(), 15), duration: 500 })
      try {
        const { kind, num } = parseEntityId(entityId)
        const next = kind === 'driver' ? num : null
        // Clicking the already highlighted driver clears the highlight.
        highlightDriver(next !== null && next === highlightedDriverId ? null : next)
      } catch {
        highlightDriver(null)
      }
      return true
    },
    [map, highlightedDriverId, highlightDriver],
  )
}