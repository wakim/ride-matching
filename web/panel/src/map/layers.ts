import type { LayerSpecification, Map as MapLibreMap } from 'maplibre-gl'
import { driverColor, passengerColor, passengerRadius } from '~/lib/colors'
import type { DriverStatus, Phase } from '~/lib/contracts'
import { isWaiting, type PanelState } from '~/lib/reconcile'
import { parseEntityId } from '~/lib/geo'

export const ENTITY_SOURCE_ID = 'entities'
export const DRIVERS_LAYER_ID = 'drivers'
export const PASSENGERS_LAYER_ID = 'passengers'
export const LABELS_LAYER_ID = 'entity-labels'

export interface EntityProperties {
  id: string
  kind: 'driver' | 'passenger'
  num: number
  color: string
  radius: number
  heading: number
  speed_kmh: number
  status: string
  ride_id: string
  phase: string
}

interface PointFeature {
  type: 'Feature'
  geometry: { type: 'Point'; coordinates: [number, number] }
  properties: EntityProperties
}
interface EntityCollection {
  type: 'FeatureCollection'
  features: PointFeature[]
}

/** Builds one GeoJSON point per position. Pure: no DOM and no map instance. */
export function buildEntities(state: PanelState): EntityCollection {
  const features: PointFeature[] = []
  for (const item of Object.values(state.positions)) {
    let kind: 'driver' | 'passenger'
    let num: number
    try {
      ;({ kind, num } = parseEntityId(item.id))
    } catch {
      continue
    }
    const ride = item.ride_id ? state.rides[item.ride_id] : undefined
    const status: DriverStatus | undefined =
      kind === 'driver' ? state.driverStatus[num] : undefined
    const phase: Phase | undefined = item.phase
    const isDriver = kind === 'driver'
    const waiting = !isDriver && Object.values(state.rides).some(
      (candidate) => candidate.passenger_id === num && isWaiting(candidate.status),
    )
    const onTrip = !isDriver && phase === 'trip'

    features.push({
      type: 'Feature',
      geometry: { type: 'Point', coordinates: [item.lng, item.lat] },
      properties: {
        id: item.id,
        kind,
        num,
        color: isDriver
          ? driverColor(status, phase, ride?.status)
          : passengerColor(waiting, onTrip),
        radius: isDriver ? 5 : passengerRadius(onTrip),
        heading: item.heading,
        speed_kmh: item.speed_kmh,
        status: status ?? (waiting ? 'REQUESTED' : 'AVAILABLE'),
        ride_id: item.ride_id ?? '',
        phase: phase ?? '',
      },
    })
  }
  return { type: 'FeatureCollection', features }
}

const driversLayer: LayerSpecification = {
  id: DRIVERS_LAYER_ID,
  type: 'circle',
  source: ENTITY_SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'driver'] as never,
  paint: {
    'circle-color': ['get', 'color'] as never,
    'circle-radius': ['interpolate', ['linear'], ['zoom'], 10, 5, 16, 7] as never,
    'circle-stroke-width': 1.5,
    'circle-stroke-color': '#ffffff',
  },
}

const passengersLayer: LayerSpecification = {
  id: PASSENGERS_LAYER_ID,
  type: 'circle',
  source: ENTITY_SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'passenger'] as never,
  paint: {
    'circle-color': ['get', 'color'] as never,
    'circle-radius': ['get', 'radius'] as never,
    'circle-stroke-width': 1,
    'circle-stroke-color': '#ffffff',
  },
}

const labelsLayer: LayerSpecification = {
  id: LABELS_LAYER_ID,
  type: 'symbol',
  source: ENTITY_SOURCE_ID,
  minzoom: 15,
  filter: ['==', ['get', 'kind'], 'driver'] as never,
  layout: {
    'text-field': ['to-string', ['get', 'num']] as never,
    'text-size': 11,
    'text-offset': [0, 1.2],
    'text-anchor': 'top',
  },
  paint: {
    'text-color': '#111827',
    'text-halo-color': '#ffffff',
    'text-halo-width': 1,
  },
}

/** Adds the GeoJSON source and the drivers/passengers/labels layers. */
export function addEntityLayers(map: MapLibreMap): void {
  map.addSource(ENTITY_SOURCE_ID, {
    type: 'geojson',
    data: { type: 'FeatureCollection', features: [] },
  })
  map.addLayer(driversLayer)
  map.addLayer(passengersLayer)
  map.addLayer(labelsLayer)
}