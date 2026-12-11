import { createServerFn } from '@tanstack/react-start'
import type { RideView, Snapshot } from '~/lib/contracts'
import type { ApiResult } from '~/lib/result'
import { readEnv } from './env'
import { rideApi } from './rideapi'

/** Public configuration for the browser: only the gateway WebSocket URL. */
export const getPublicConfig = createServerFn({ method: 'GET' }).handler(async () => ({
  gatewayWsUrl: readEnv().gatewayWsUrl,
}))

/** Active rides snapshot, with ops token obtained on the server. */
export const getSnapshot = createServerFn({ method: 'GET' }).handler(
  async (): Promise<ApiResult<Snapshot>> =>
    rideApi<Snapshot>('/v1/rides?status=active', { as: { role: 'ops' } }),
)

/** One ride by id, used to complete rides created from partial events. */
export const getRide = createServerFn({ method: 'GET' })
  .validator((data: { id: string }) => data)
  .handler(async ({ data }): Promise<ApiResult<RideView>> =>
    rideApi<RideView>(`/v1/rides/${encodeURIComponent(data.id)}`, { as: { role: 'ops' } }),
  )