import type { ApiResult } from '~/lib/result'
import { fail, ok } from '~/lib/result'
import { readEnv } from './env'
import { getToken, invalidate, type DevIdentity } from './tokens'

export interface RideApiOptions {
  method?: 'GET' | 'POST' | 'PUT' | 'DELETE'
  body?: unknown
  headers?: Record<string, string>
  as: DevIdentity
}

function log(path: string, status: number, started: number): void {
  console.log(
    JSON.stringify({
      level: 'info',
      msg: 'rideapi',
      path,
      status,
      ms: Date.now() - started,
    }),
  )
}

/** Calls the Ride API with a server-side dev token. Never throws for HTTP errors. */
export async function rideApi<T>(path: string, options: RideApiOptions): Promise<ApiResult<T>> {
  const started = Date.now()
  let token: string
  try {
    token = await getToken(options.as)
  } catch {
    log(path, 0, started)
    return fail(0, 'network', 'Não foi possível obter o token de desenvolvimento')
  }

  const url = `${readEnv().rideApiUrl}${path.startsWith('/') ? path : `/${path}`}`
  let retried = false

  try {
    while (true) {
      const response = await fetch(url, {
        method: options.method ?? 'GET',
        headers: {
          authorization: `Bearer ${token}`,
          'content-type': 'application/json',
          ...options.headers,
        },
        body: options.body === undefined ? undefined : JSON.stringify(options.body),
        signal: AbortSignal.timeout(8000),
      })
      log(path, response.status, started)

      if (response.status === 401 && !retried) {
        invalidate(options.as)
        token = await getToken(options.as)
        retried = true
        continue
      }

      const text = await response.text()
      if (!response.ok) {
        let error = 'http_error'
        let message = `HTTP ${response.status}`
        try {
          const parsed = JSON.parse(text) as { error?: string; message?: string }
          error = parsed.error ?? error
          message = parsed.message ?? message
        } catch {
          // Non-JSON error body: keep the generic message.
        }
        return fail(response.status, error, message)
      }
      if (response.status === 204 || text === '') return ok(response.status, undefined as T)
      return ok(response.status, JSON.parse(text) as T)
    }
  } catch {
    log(path, 0, started)
    return fail(0, 'network', 'Não foi possível conectar à Ride API')
  }
}