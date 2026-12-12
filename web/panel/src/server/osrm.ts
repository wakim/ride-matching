import type { LatLng } from '~/lib/contracts'
import type { ApiResult } from '~/lib/result'
import { fail, ok } from '~/lib/result'
import type { RoutePreview } from '~/lib/route'
import { readEnv } from './env'

interface OsrmRoute {
  distance: number
  duration: number
  geometry: { coordinates: [number, number][] }
}

interface OsrmResponse {
  code: string
  message?: string
  routes?: OsrmRoute[]
}

/** OSRM expects `lng,lat` with 6 decimals. */
function coord(point: LatLng): string {
  return `${point.lng.toFixed(6)},${point.lat.toFixed(6)}`
}

function log(status: number, started: number): void {
  console.log(
    JSON.stringify({
      level: 'info',
      msg: 'osrm',
      path: '/route/v1/driving',
      status,
      ms: Date.now() - started,
    }),
  )
}

/**
 * Road route between two points through the Rio OSRM (read-only GET /route).
 * Never throws for HTTP errors: the caller falls back to a straight line.
 */
export async function osrmRoute(from: LatLng, to: LatLng): Promise<ApiResult<RoutePreview>> {
  const started = Date.now()
  const url = `${readEnv().osrmUrl}/route/v1/driving/${coord(from)};${coord(to)}?overview=full&geometries=geojson&steps=false`
  try {
    const response = await fetch(url, { signal: AbortSignal.timeout(4000) })
    const text = await response.text()
    log(response.status, started)
    let parsed: OsrmResponse | undefined
    try {
      parsed = JSON.parse(text) as OsrmResponse
    } catch {
      // Non-JSON body: reported as a generic OSRM error below.
    }
    if (!response.ok) {
      return fail(response.status, 'osrm_error', parsed?.message ?? `HTTP ${response.status}`)
    }
    const route = parsed?.routes?.[0]
    if (parsed?.code !== 'Ok' || !route) {
      return fail(422, 'no_route', parsed?.message ?? 'OSRM did not find a route')
    }
    return ok(200, {
      coordinates: route.geometry.coordinates,
      distanceM: Math.round(route.distance),
      durationS: Math.round(route.duration),
    })
  } catch {
    log(0, started)
    return fail(0, 'network', 'Não foi possível conectar ao OSRM')
  }
}
