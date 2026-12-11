import type { ApiResult } from '~/lib/result'
import { fail, ok } from '~/lib/result'
import { readEnv } from './env'

export type InternalTarget = 'simulator' | 'worker'

function log(target: InternalTarget, path: string, status: number, started: number): void {
  console.log(
    JSON.stringify({ level: 'info', msg: target, path, status, ms: Date.now() - started }),
  )
}

/** Calls an internal service (no dev token); used by W03 simulator/worker functions. */
export async function internalFetch<T>(
  target: InternalTarget,
  path: string,
  init: RequestInit = {},
): Promise<ApiResult<T>> {
  const started = Date.now()
  const base = target === 'simulator' ? readEnv().simulatorUrl : readEnv().workerAdminUrl
  const url = `${base}${path.startsWith('/') ? path : `/${path}`}`
  try {
    const response = await fetch(url, {
      ...init,
      headers: { 'content-type': 'application/json', ...init.headers },
      signal: AbortSignal.timeout(8000),
    })
    log(target, path, response.status, started)
    const text = await response.text()
    if (!response.ok) {
      let error = 'http_error'
      let message = `HTTP ${response.status}`
      try {
        const parsed = JSON.parse(text) as { error?: string; message?: string }
        error = parsed.error ?? error
        message = parsed.message ?? message
      } catch {
        // keep generic message
      }
      return fail(response.status, error, message)
    }
    if (response.status === 204 || text === '') return ok(response.status, undefined as T)
    return ok(response.status, JSON.parse(text) as T)
  } catch {
    log(target, path, 0, started)
    return fail(0, 'network', `Não foi possível conectar a ${target}`)
  }
}