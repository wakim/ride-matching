import type { LayerSpecification, Map as MapLibreMap } from 'maplibre-gl'
import { driverColor, passengerColor } from '~/lib/colors'
import type { DriverStatus, Phase } from '~/lib/contracts'
import { activeRideForDriver, isWaiting, type PanelState } from '~/lib/reconcile'
import { parseEntityId } from '~/lib/geo'

export const ENTITY_SOURCE_ID = 'entities'
export const DRIVERS_LAYER_ID = 'drivers'
export const PASSENGERS_LAYER_ID = 'passengers'
export const CAR_ICON_LAYER_ID = 'driver-icons'
export const DRIVER_HIGHLIGHT_LAYER_ID = 'driver-highlight'
export const PASSENGER_ICON_LAYER_ID = 'passenger-icons'
export const LABELS_LAYER_ID = 'entity-labels'

const CAR_ICON_ID = 'car-glyph'
const PASSENGER_ICON_ID = 'passenger-glyph'

/** Every layer that carries entity features, for clicks, hovers and hit-testing. */
export const ENTITY_LAYER_IDS = [
  LABELS_LAYER_ID,
  PASSENGER_ICON_LAYER_ID,
  CAR_ICON_LAYER_ID,
  PASSENGERS_LAYER_ID,
  DRIVER_HIGHLIGHT_LAYER_ID,
  DRIVERS_LAYER_ID,
]

export interface EntityProperties {
  id: string
  kind: 'driver' | 'passenger'
  num: number
  color: string
  heading: number
  speed_kmh: number
  status: string
  ride_id: string
  phase: string
}

interface PointFeature {
  type: 'Feature'
  /** Full entity id; MapLibre uses it to key feature-state (e.g. the highlight). */
  id: string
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
    const isDriver = kind === 'driver'
    // The position may not carry the ride yet (e.g. right after the simulator
    // restarts): fall back to the active ride the panel knows for this car.
    let rideId = item.ride_id ?? ''
    let phase: Phase | undefined = item.phase
    if (isDriver && (!rideId || !phase)) {
      const inferred = activeRideForDriver(state.rides, num)
      if (inferred) {
        rideId = inferred.rideId
        phase = inferred.phase
      }
    }
    const ride = rideId ? state.rides[rideId] : undefined
    const status: DriverStatus | undefined = isDriver ? state.driverStatus[num] : undefined
    const waiting = !isDriver && Object.values(state.rides).some(
      (candidate) => candidate.passenger_id === num && isWaiting(candidate.status),
    )
    const onTrip = !isDriver && phase === 'trip'

    features.push({
      type: 'Feature',
      id: item.id,
      geometry: { type: 'Point', coordinates: [item.lng, item.lat] },
      properties: {
        id: item.id,
        kind,
        num,
        color: isDriver
          ? driverColor(status, phase, ride?.status)
          : passengerColor(waiting, onTrip),
        heading: item.heading,
        speed_kmh: item.speed_kmh,
        status: status ?? (waiting ? 'REQUESTED' : 'AVAILABLE'),
        ride_id: rideId,
        phase: phase ?? '',
      },
    })
  }
  return { type: 'FeatureCollection', features }
}

/** True when MapView marked this feature as the highlighted driver. */
const isHighlighted = ['boolean', ['feature-state', 'highlighted'], false] as never

/** Zoom-interpolated size stops of one marker at scale 1. */
type SizeStops = ReadonlyArray<readonly [number, number]>

const DRIVER_RADIUS: SizeStops = [
  [10, 6],
  [14, 8],
  [16, 10],
]
const DRIVER_HALO_RADIUS: SizeStops = [
  [10, 15],
  [14, 21],
  [16, 27],
]
const PASSENGER_RADIUS: SizeStops = [
  [10, 4],
  [16, 7],
]
const CAR_ICON_SIZE: SizeStops = [
  [10, 0.42],
  [16, 0.72],
]
const PASSENGER_ICON_SIZE: SizeStops = [
  [10, 0.26],
  [16, 0.48],
]

/** MapLibre interpolate expression with every stop multiplied by scale. */
function scaledSize(stops: SizeStops, scale: number): unknown {
  return [
    'interpolate',
    ['linear'],
    ['zoom'],
    ...stops.flatMap(([zoom, size]) => [zoom, size * scale]),
  ]
}

const driversLayer: LayerSpecification = {
  id: DRIVERS_LAYER_ID,
  type: 'circle',
  source: ENTITY_SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'driver'] as never,
  paint: {
    'circle-color': ['get', 'color'] as never,
    'circle-radius': scaledSize(DRIVER_RADIUS, 1) as never,
    'circle-stroke-width': ['case', isHighlighted, 3, 1.5] as never,
    'circle-stroke-color': ['case', isHighlighted, '#0f172a', '#ffffff'] as never,
    'circle-stroke-opacity': 0.9,
  },
}

/** Halo drawn under the highlighted driver so it stands out from the other cars. */
const driverHighlightLayer: LayerSpecification = {
  id: DRIVER_HIGHLIGHT_LAYER_ID,
  type: 'circle',
  source: ENTITY_SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'driver'] as never,
  paint: {
    'circle-color': 'rgba(255, 255, 255, 0.5)',
    // "zoom" must be the input of a top-level interpolate/step: keep it at the
    // top and hide the halo with the opacities when the driver is not highlighted.
    'circle-radius': scaledSize(DRIVER_HALO_RADIUS, 1) as never,
    'circle-opacity': ['case', isHighlighted, 1, 0] as never,
    'circle-stroke-color': '#0f172a',
    'circle-stroke-width': 2.5,
    'circle-stroke-opacity': ['case', isHighlighted, 0.9, 0] as never,
  },
}

const passengersLayer: LayerSpecification = {
  id: PASSENGERS_LAYER_ID,
  type: 'circle',
  source: ENTITY_SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'passenger'] as never,
  paint: {
    'circle-color': ['get', 'color'] as never,
    'circle-radius': scaledSize(PASSENGER_RADIUS, 1) as never,
    'circle-stroke-width': 1,
    'circle-stroke-color': '#ffffff',
  },
}

const carIconLayer: LayerSpecification = {
  id: CAR_ICON_LAYER_ID,
  type: 'symbol',
  source: ENTITY_SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'driver'] as never,
  layout: {
    'icon-image': CAR_ICON_ID,
    'icon-size': scaledSize(CAR_ICON_SIZE, 1) as never,
    'icon-rotate': ['get', 'heading'] as never,
    'icon-rotation-alignment': 'map',
    'icon-allow-overlap': true,
    'icon-ignore-placement': true,
  },
}

const passengerIconLayer: LayerSpecification = {
  id: PASSENGER_ICON_LAYER_ID,
  type: 'symbol',
  source: ENTITY_SOURCE_ID,
  filter: ['==', ['get', 'kind'], 'passenger'] as never,
  layout: {
    'icon-image': PASSENGER_ICON_ID,
    'icon-size': scaledSize(PASSENGER_ICON_SIZE, 1) as never,
    'icon-allow-overlap': true,
    'icon-ignore-placement': true,
  },
}

const labelsLayer: LayerSpecification = {
  id: LABELS_LAYER_ID,
  type: 'symbol',
  source: ENTITY_SOURCE_ID,
  minzoom: 15,
  layout: {
    'text-field': ['to-string', ['get', 'num']] as never,
    'text-size': 11,
    'text-offset': [0, 1.6],
    'text-anchor': 'top',
    'text-allow-overlap': true,
    'text-ignore-placement': true,
  },
  paint: {
    'text-color': '#111827',
    'text-halo-color': '#ffffff',
    'text-halo-width': 1.2,
  },
}

const GLYPH_UNITS = 24
const GLYPH_SCALE = 3

/** Rasterizes a 24-unit glyph and registers it as a map image. */
function addGlyph(
  map: MapLibreMap,
  id: string,
  draw: (ctx: CanvasRenderingContext2D) => void,
): void {
  const size = GLYPH_UNITS * GLYPH_SCALE
  const canvas = document.createElement('canvas')
  canvas.width = size
  canvas.height = size
  const ctx = canvas.getContext('2d')
  if (!ctx) return
  ctx.scale(GLYPH_SCALE, GLYPH_SCALE)
  draw(ctx)
  map.addImage(id, ctx.getImageData(0, 0, size, size), { pixelRatio: GLYPH_SCALE })
}

function addEntityGlyphs(map: MapLibreMap): void {
  addGlyph(map, CAR_ICON_ID, (ctx) => {
    // Top view, front pointing up, so icon-rotate follows the heading.
    const outline = new Path2D(
      'M8 1.5h8A2.5 2.5 0 0 1 18.5 4v15a2.5 2.5 0 0 1-2.5 2.5h-1.8l-.9 1.5h-4.6l-.9-1.5H8A2.5 2.5 0 0 1 5.5 19V4A2.5 2.5 0 0 1 8 1.5Z',
    )
    outline.addPath(new Path2D('M8.5 6.5A1.5 1.5 0 0 1 10 5h4a1.5 1.5 0 0 1 1.5 1.5V10h-7V6.5Z'))
    outline.addPath(new Path2D('M8.5 13.5h7v4A1.5 1.5 0 0 1 14 19h-4a1.5 1.5 0 0 1-1.5-1.5v-4Z'))
    ctx.fillStyle = '#ffffff'
    ctx.strokeStyle = 'rgba(15, 23, 42, 0.55)'
    ctx.lineWidth = 0.9
    ctx.lineJoin = 'round'
    ctx.fill(outline, 'evenodd')
    ctx.stroke(outline)
  })

  addGlyph(map, PASSENGER_ICON_ID, (ctx) => {
    ctx.fillStyle = '#ffffff'
    ctx.strokeStyle = '#ffffff'
    ctx.lineWidth = 2
    ctx.lineCap = 'round'
    ctx.lineJoin = 'round'
    ctx.beginPath()
    ctx.arc(12, 4.6, 2.1, 0, Math.PI * 2)
    ctx.fill()
    ctx.stroke(new Path2D('M12 7.6v5.2M7.2 9.6l4.8 1.2 4.8-1.2M12 12.8 9 20M12 12.8 15 20'))
  })
}

/**
 * Applies the marker scale to the car and passenger layers (circles, icons and
 * the driver halo) without rebuilding the source. Layers not added yet are
 * skipped, so it is safe to call before the map finishes loading.
 */
export function applyEntityScale(map: MapLibreMap, scale: number): void {
  const paint = (layerId: string, property: 'circle-radius', value: unknown) => {
    if (map.getLayer(layerId)) map.setPaintProperty(layerId, property, value as never)
  }
  const layout = (layerId: string, property: 'icon-size', value: unknown) => {
    if (map.getLayer(layerId)) map.setLayoutProperty(layerId, property, value as never)
  }
  paint(DRIVERS_LAYER_ID, 'circle-radius', scaledSize(DRIVER_RADIUS, scale))
  paint(DRIVER_HIGHLIGHT_LAYER_ID, 'circle-radius', scaledSize(DRIVER_HALO_RADIUS, scale))
  paint(PASSENGERS_LAYER_ID, 'circle-radius', scaledSize(PASSENGER_RADIUS, scale))
  layout(CAR_ICON_LAYER_ID, 'icon-size', scaledSize(CAR_ICON_SIZE, scale))
  layout(PASSENGER_ICON_LAYER_ID, 'icon-size', scaledSize(PASSENGER_ICON_SIZE, scale))
}

/** Adds the GeoJSON source, glyphs and the drivers/passengers/icons/labels layers. */
export function addEntityLayers(map: MapLibreMap): void {
  map.addSource(ENTITY_SOURCE_ID, {
    type: 'geojson',
    data: { type: 'FeatureCollection', features: [] },
  })
  addEntityGlyphs(map)
  map.addLayer(driversLayer)
  map.addLayer(driverHighlightLayer)
  map.addLayer(passengersLayer)
  map.addLayer(carIconLayer)
  map.addLayer(passengerIconLayer)
  map.addLayer(labelsLayer)
}
