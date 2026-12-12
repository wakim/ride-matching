/** Small formatting helpers shared by the Simulator and Tests tabs. */

/** `1,2 s`, `42 s`, `3 min 7 s` (pt-BR decimal comma, matching the panel). */
export function formatDuration(ms: number): string {
  const seconds = Math.max(0, ms) / 1000
  if (seconds < 10) return `${seconds.toFixed(1).replace('.', ',')} s`
  if (seconds < 60) return `${Math.round(seconds)} s`
  const minutes = Math.floor(seconds / 60)
  return `${minutes} min ${Math.round(seconds % 60)} s`
}

/** Relative log timestamp: `+0,0 s`, `+12,4 s`. */
export function formatOffset(ms: number): string {
  return `+${(Math.max(0, ms) / 1000).toFixed(1).replace('.', ',')} s`
}

/** `18:03:42` in the browser locale. */
export function formatClock(ms: number): string {
  return new Date(ms).toLocaleTimeString()
}

/** Short ride/offer id for logs: `0b7c1a2f…`. */
export function shortId(id: string): string {
  return id.length <= 10 ? id : `${id.slice(0, 8)}…`
}
