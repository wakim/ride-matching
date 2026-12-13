import { useCallback, useEffect, useMemo, useRef } from 'react'
import type { LayerSpecification, Map as MapLibreMap, PaddingOptions } from 'maplibre-gl'
import type { LatLng } from '~/lib/contracts'
import { haversine, parseEntityId, toLngLat } from '~/lib/geo'
import { phaseForRide } from '~/lib/reconcile'
import { usePanelStore } from '~/lib/store'
import { useMapInstance } from '~/map/map-context'
import { getRoute } from '~/server/functions'
import { isTerminal } from './actions'
import { useRidesFeatureStore } from './store'

/** The car route is refetched only after the car moved this far. */
const ROUTE_REFRESH_M = 150

/** Padding that leaves the fitted target spanning 80% of the map (10% per side). */
function fitPadding(map: MapLibreMap): PaddingOptions {
  const { clientWidth, clientHeight } = map.getContainer()
  return {
    top: clientHeight * 0.1,
    bottom: clientHeight * 0.1,
    left: clientWidth * 0.1,
    right: clientWidth * 0.1,
  }
}

/** Bounding box of [lng, lat] points, in MapLibre's order. */
function boundsOf(points: [number, number][]): [[number, number], [number, number]] {
  let minLng = Infinity
  let minLat = Infinity
  let maxLng = -Infinity
  let maxLat = -Infinity
  for (const [lng, lat] of points) {
    if (lng < minLng) minLng = lng
    if (lat < minLat) minLat = lat
    if (lng > maxLng) maxLng = lng
    if (lat > maxLat) maxLat = lat
  }
  return [
    [minLng, minLat],
    [maxLng, maxLat],
  ]
}

const SOURCE_ID = 'ride-overlay'
const LINE_LAYER_ID = 'ride-overlay-line'
const ROUTE_LAYER_ID = 'ride-overlay-route'
const CAR_LINE_LAYER_ID = 'ride-overlay-car-line'
const CAR_ROUTE_LAYER_ID = 'ride-overlay-car-route'
const PICKUP_LAYER_ID = 'ride-overlay-pickup'
const DEST_LAYER_ID = 'ride-overlay-dest'
const LABEL_LAYER_ID = 'ride-overlay-labels'

/** What the overlay draws: a request selection, a highlighted ride or a focused car. */
export interface OverlayTarget {
  pickup: LatLng
  dest?: LatLng
  /** OSRM geometry in [lng, lat]; when absent a straight dashed line is drawn. */
  route?: [number, number][]
  /** Route from the car to its next target (the pickup or the destination). */
  car?: { origin: LatLng; target: LatLng; route?: [number, number][] }
}

interface OverlayFeature {
  type: 'Feature'
  geometry:
    | { type: 'Point'; coordinates: [number, number] }
    | { type: 'LineString'; coordinates: [number, number][] }
  properties: {
    kind: 'pickup' | 'dest' | 'line' | 'route' | 'car-line' | 'car-route'
    label: string
  }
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
  if (target.car) {
    const carRoute = target.car.route && target.car.route.length > 1 ? target.car.route : null
    features.push({
      type: 'Feature',
      geometry: {
        type: 'LineString',
        coordinates: carRoute ?? [toLngLat(target.car.origin), toLngLat(target.car.target)],
      },
      properties: { kind: carRoute ? 'car-route' : 'car-line', label: '' },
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

const carLineLayer: LayerSpecification = {
  id: CAR_LINE_LAYER_ID,
  type: 'line',
  source: SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'car-line'] as never,
  paint: { 'line-color': '#f59e0b', 'line-width': 2, 'line-dasharray': [2, 2] },
}

const carRouteLayer: LayerSpecification = {
  id: CAR_ROUTE_LAYER_ID,
  type: 'line',
  source: SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'car-route'] as never,
  layout: { 'line-cap': 'round', 'line-join': 'round' },
  paint: { 'line-color': '#f97316', 'line-width': 4, 'line-opacity': 0.9 },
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
  for (const layer of [
    lineLayer,
    routeLayer,
    carLineLayer,
    carRouteLayer,
    pickupLayer,
    destLayer,
    labelLayer,
  ]) {
    if (!map.getLayer(layer.id)) map.addLayer(layer)
  }
  return true
}

/** Draws the active selection, highlighted ride or focused car; owns their OSRM previews. */
export function MapOverlay() {
  const map = useMapInstance()
  const selection = useRidesFeatureStore((state) => state.selection)
  const rideId = useRidesFeatureStore((state) => state.highlightedRideId)
  const focusedCar = useRidesFeatureStore((state) => state.focusedCar)
  const focusedRideId = focusedCar?.rideId ?? null
  const beginCarRoute = useRidesFeatureStore((state) => state.beginCarRoute)
  const setCarRoute = useRidesFeatureStore((state) => state.setCarRoute)
  const setRideRoute = useRidesFeatureStore((state) => state.setRideRoute)
  const setCarRouteError = useRidesFeatureStore((state) => state.setCarRouteError)
  const rideRouteRequest = useRef(0)

  const ride = usePanelStore((state) =>
    rideId ? (state.rides[rideId] ?? state.finished.find((r) => r.id === rideId)) : undefined,
  )
  const focusedRide = usePanelStore((state) =>
    focusedRideId
      ? (state.rides[focusedRideId] ?? state.finished.find((r) => r.id === focusedRideId))
      : undefined,
  )
  const car = usePanelStore((state) =>
    focusedCar ? state.positions[`driver:${focusedCar.driverId}`] : undefined,
  )
  // The position carries the live phase (pickup → trip), so the target follows it.
  const focusedPhase = car?.phase ?? focusedCar?.phase ?? null

  // A finished ride no longer has a car to follow.
  const focusedRideStatus = focusedRide?.status
  useEffect(() => {
    if (focusedRideStatus && isTerminal(focusedRideStatus)) {
      useRidesFeatureStore.getState().clearCarFocus()
    }
  }, [focusedRideStatus])

  // The ride status advances the phase (pickup → trip) even when the car
  // position does not carry it, e.g. right after a simulator restart.
  useEffect(() => {
    if (!focusedRideId || !focusedRideStatus) return
    const phase = phaseForRide(focusedRideStatus)
    if (phase) useRidesFeatureStore.getState().setFocusedPhase(focusedRideId, phase)
  }, [focusedRideId, focusedRideStatus])

  // Whole-ride route (pickup → destination): refetched when the ride changes.
  const focusedRideVersion = focusedRide?.version ?? null
  useEffect(() => {
    if (!focusedRideId) return
    const panel = usePanelStore.getState()
    const detail = panel.rides[focusedRideId] ?? panel.finished.find((r) => r.id === focusedRideId)
    if (!detail) return
    const request = ++rideRouteRequest.current
    void getRoute({ data: { from: detail.pickup, to: detail.dest } })
      .then((result) => {
        if (rideRouteRequest.current !== request) return
        if (result.ok) setRideRoute(focusedRideId, result.data)
        else setCarRouteError(focusedRideId, `${result.error}: ${result.message}`)
      })
      .catch((error: unknown) => {
        if (rideRouteRequest.current === request) {
          setCarRouteError(focusedRideId, error instanceof Error ? error.message : 'network')
        }
      })
  }, [focusedRideId, focusedRideVersion, setRideRoute, setCarRouteError])

  // Car route (car → next target): throttled by distance so the 1 s position
  // pushes do not hammer OSRM.
  const carLat = car?.lat
  const carLng = car?.lng
  useEffect(() => {
    if (!focusedRideId || !focusedPhase || carLat === undefined || carLng === undefined) return
    const panel = usePanelStore.getState()
    const detail = panel.rides[focusedRideId] ?? panel.finished.find((r) => r.id === focusedRideId)
    if (!detail) return
    const origin: LatLng = { lat: carLat, lng: carLng }
    const target = focusedPhase === 'trip' ? detail.dest : detail.pickup
    const current = useRidesFeatureStore.getState().focusedCar
    if (!current || current.rideId !== focusedRideId) return
    const sameTarget =
      current.routeTarget?.lat === target.lat && current.routeTarget?.lng === target.lng
    if (current.routeOrigin && sameTarget && haversine(current.routeOrigin, origin) < ROUTE_REFRESH_M) {
      return
    }
    beginCarRoute(focusedRideId, origin, target)
    void getRoute({ data: { from: origin, to: target } })
      .then((result) => {
        const now = useRidesFeatureStore.getState().focusedCar
        // A newer focus or a newer request for this car wins.
        if (!now || now.rideId !== focusedRideId || !now.routeOrigin) return
        if (haversine(now.routeOrigin, origin) > 1) return
        if (now.routeTarget?.lat !== target.lat || now.routeTarget?.lng !== target.lng) return
        if (result.ok) setCarRoute(focusedRideId, origin, target, result.data)
        else setCarRouteError(focusedRideId, `${result.error}: ${result.message}`)
      })
      .catch((error: unknown) => {
        const now = useRidesFeatureStore.getState().focusedCar
        if (now?.rideId !== focusedRideId) return
        setCarRouteError(focusedRideId, error instanceof Error ? error.message : 'network')
      })
  }, [
    focusedRideId,
    focusedRideVersion,
    focusedPhase,
    carLat,
    carLng,
    beginCarRoute,
    setCarRoute,
    setCarRouteError,
  ])

  const target = useMemo<OverlayTarget | null>(() => {
    if (selection) {
      return {
        pickup: selection.pickup,
        dest: selection.dest,
        route: selection.route?.coordinates,
      }
    }
    if (focusedCar && focusedRide) {
      const origin = car ? { lat: car.lat, lng: car.lng } : focusedCar.routeOrigin
      if (!origin) return null
      return {
        pickup: focusedRide.pickup,
        dest: focusedRide.dest,
        route: focusedCar.rideRoute?.coordinates,
        car: {
          origin,
          target: focusedPhase === 'trip' ? focusedRide.dest : focusedRide.pickup,
          route: focusedCar.carRoute?.coordinates,
        },
      }
    }
    if (ride) return { pickup: ride.pickup, dest: ride.dest }
    return null
  }, [selection, focusedCar, focusedPhase, focusedRide, car, ride])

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

  // Refit only when the selection target changes, not on every event. Route
  // readiness is part of the key so the fit wraps the real road geometry once
  // OSRM answers (the straight line is fitted until then).
  const selectionKey = selection
    ? `${selection.passengerId}:${selection.dest ? `${selection.dest.lat},${selection.dest.lng}` : 'pickup'}:${selection.route ? 'route' : 'line'}`
    : null
  useEffect(() => {
    if (!map) return
    if (selectionKey && selection) {
      // A new selection takes over the camera; drop the car focus.
      useRidesFeatureStore.getState().clearCarFocus()
      const a = toLngLat(selection.pickup)
      if (!selection.dest) {
        map.easeTo({ center: a, zoom: Math.max(map.getZoom(), 15), duration: 400 })
        return
      }
      const b = toLngLat(selection.dest)
      const points = selection.route?.coordinates.length ? selection.route.coordinates : [a, b]
      map.fitBounds(boundsOf(points), { padding: fitPadding(map), duration: 500 })
      return
    }
    if (!ride) return
    // Highlighting a ride refits the map; drop the car focus.
    useRidesFeatureStore.getState().clearCarFocus()
    const bounds = boundsOf([toLngLat(ride.pickup), toLngLat(ride.dest)])
    map.fitBounds(bounds, { padding: fitPadding(map), duration: 500 })
  }, [map, selectionKey, rideId]) // eslint-disable-line react-hooks/exhaustive-deps

  return null
}

/**
 * Toggles the camera follow of a gateway entity (used by the "Driver 42" button
 * in an offer card). Returns false when the position is not available in the
 * current viewport. MapView owns the camera: it centers on the driver and keeps
 * them centered as positions arrive. At zoom 15+ the entity number labels show,
 * so the followed car is identifiable.
 */
export function useFocusEntity(): (entityId: string) => boolean {
  const toggleFollowDriver = useRidesFeatureStore((state) => state.toggleFollowDriver)
  return useCallback(
    (entityId: string) => {
      if (!usePanelStore.getState().positions[entityId]) return false
      try {
        const { kind, num } = parseEntityId(entityId)
        if (kind !== 'driver') return false
        toggleFollowDriver(num)
        return true
      } catch {
        return false
      }
    },
    [toggleFollowDriver],
  )
}