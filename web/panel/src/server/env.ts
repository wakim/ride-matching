/** Server-only environment reading. Never import this module from client code. */
export interface PanelEnv {
  rideApiUrl: string
  gatewayWsUrl: string
  simulatorUrl: string
  workerAdminUrl: string
  osrmUrl: string
  port: number
}

const DEFAULTS: PanelEnv = {
  rideApiUrl: 'http://rideapi.rm.svc:8080',
  gatewayWsUrl: 'ws://localhost:18083/ws',
  simulatorUrl: 'http://simulator.rm.svc:8080',
  workerAdminUrl: 'http://worker.rm.svc:9090',
  osrmUrl: 'http://osrm.rm.svc:5000',
  port: 3000,
}

function readUrl(name: string, fallback: string): string {
  const raw = (process.env[name] ?? '').trim() || fallback
  try {
    const url = new URL(raw)
    if (!['http:', 'https:', 'ws:', 'wss:'].includes(url.protocol)) {
      throw new Error('unsupported protocol')
    }
    return raw.replace(/\/+$/, '')
  } catch {
    throw new Error(`Invalid ${name}: ${raw}`)
  }
}

/** Reads config per request (env may be injected at runtime), with contract defaults. */
export function readEnv(): PanelEnv {
  const port = Number(process.env.PORT ?? DEFAULTS.port)
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    throw new Error(`Invalid PORT: ${process.env.PORT}`)
  }
  return {
    rideApiUrl: readUrl('RIDEAPI_URL', DEFAULTS.rideApiUrl),
    gatewayWsUrl: readUrl('GATEWAY_WS_URL', DEFAULTS.gatewayWsUrl),
    simulatorUrl: readUrl('SIMULATOR_URL', DEFAULTS.simulatorUrl),
    workerAdminUrl: readUrl('WORKER_ADMIN_URL', DEFAULTS.workerAdminUrl),
    osrmUrl: readUrl('OSRM_URL', DEFAULTS.osrmUrl),
    port,
  }
}