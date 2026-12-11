import { readEnv } from './env'

export type DevIdentity = { role: 'ops' } | { role: 'driver'; id: number }

interface CachedToken {
  token: string
  expMs: number
}

const cache = new Map<string, CachedToken>()
const inflight = new Map<string, Promise<string>>()
const RENEW_BEFORE_MS = 10 * 60 * 1000

function keyOf(who: DevIdentity): string {
  return who.role === 'ops' ? 'ops' : `driver:${who.id}`
}

/** Decodes the JWT payload to read `exp` without verifying the signature. */
function decodeExp(token: string): number {
  const payload = token.split('.')[1]
  if (!payload) return 0
  const base64 = payload.replace(/-/g, '+').replace(/_/g, '/')
  const decoded = JSON.parse(atob(base64)) as { exp?: number }
  return Number(decoded.exp ?? 0) * 1000
}

/**
 * Gets a dev token from the Ride API, cached until 10 minutes before expiry.
 * Concurrent callers for the same identity share one request.
 */
export async function getToken(who: DevIdentity): Promise<string> {
  const key = keyOf(who)
  const cached = cache.get(key)
  if (cached && cached.expMs - Date.now() > RENEW_BEFORE_MS) return cached.token

  const pending = inflight.get(key)
  if (pending) return pending

  const request = (async () => {
    const { rideApiUrl } = readEnv()
    const body = who.role === 'ops' ? { role: 'ops' } : { role: 'driver', id: who.id }
    const response = await fetch(`${rideApiUrl}/v1/dev/token`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(8000),
    })
    if (!response.ok) throw new Error(`dev token request failed: ${response.status}`)
    const data = (await response.json()) as { token: string }
    cache.set(key, { token: data.token, expMs: decodeExp(data.token) })
    return data.token
  })()

  inflight.set(key, request)
  try {
    return await request
  } finally {
    inflight.delete(key)
  }
}

/** Drops a cached token so the next call requests a new one (retry after 401). */
export function invalidate(who: DevIdentity): void {
  cache.delete(keyOf(who))
}