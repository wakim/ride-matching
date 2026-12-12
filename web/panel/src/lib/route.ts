/** Panel-internal road-route preview (not a docs/contracts type). */
export interface RoutePreview {
  /** GeoJSON order: [lng, lat]. */
  coordinates: [number, number][]
  distanceM: number
  durationS: number
}

/** Short distance label: metres below 1 km, otherwise one decimal in km. */
export function formatDistance(metres: number): string {
  return metres >= 1000 ? `${(metres / 1000).toFixed(1)} km` : `${Math.round(metres)} m`
}

/** Short duration label: seconds below 1 min, otherwise rounded minutes. */
export function formatDuration(seconds: number): string {
  const minutes = Math.round(seconds / 60)
  return minutes >= 1 ? `${minutes} min` : `${Math.round(seconds)} s`
}
