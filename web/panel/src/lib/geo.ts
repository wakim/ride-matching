import type { BBox, LatLng } from './contracts'

/** Rio bounding box from docs/contracts/config.md. */
export const RIO_BBOX: BBox = [-43.8, -23.08, -43.09, -22.74]
/** MapLibre uses `[lng, lat]`. */
export const RIO_CENTER: [number, number] = [-43.1729, -22.9068]
export const MAP_MAX_BOUNDS: [[number, number], [number, number]] = [
  [-43.85, -23.13],
  [-43.04, -22.69],
]

/** Converts `{lat, lng}` (contracts) into `[lng, lat]` (MapLibre/GeoJSON). */
export function toLngLat(point: LatLng): [number, number] {
  return [point.lng, point.lat]
}

/** Clamps a viewport to the Rio bbox so the gateway never receives an unbounded area. */
export function clampBBox(bbox: BBox): BBox {
  const [minLng, minLat, maxLng, maxLat] = bbox
  return [
    Math.min(Math.max(minLng, RIO_BBOX[0]), RIO_BBOX[2]),
    Math.min(Math.max(minLat, RIO_BBOX[1]), RIO_BBOX[3]),
    Math.min(Math.max(maxLng, RIO_BBOX[0]), RIO_BBOX[2]),
    Math.min(Math.max(maxLat, RIO_BBOX[1]), RIO_BBOX[3]),
  ]
}

/** Haversine distance in metres (used by W02 for pickup/destination checks). */
export function haversine(a: LatLng, b: LatLng): number {
  const toRad = (degrees: number) => (degrees * Math.PI) / 180
  const dLat = toRad(b.lat - a.lat)
  const dLng = toRad(b.lng - a.lng)
  const lat1 = toRad(a.lat)
  const lat2 = toRad(b.lat)
  const h =
    Math.sin(dLat / 2) ** 2 + Math.cos(lat1) * Math.cos(lat2) * Math.sin(dLng / 2) ** 2
  return 2 * 6371000 * Math.asin(Math.min(1, Math.sqrt(h)))
}

/** Parses a full `entity_id` from the gateway into its kind and numeric id. */
export function parseEntityId(id: string): { kind: 'driver' | 'passenger'; num: number } {
  const match = /^(driver|passenger):(\d+)$/.exec(id)
  if (!match) throw new Error(`invalid entity_id: ${id}`)
  return { kind: match[1] as 'driver' | 'passenger', num: Number(match[2]) }
}