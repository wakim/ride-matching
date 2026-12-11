import { useEffect, useMemo, useState } from 'react'
import { serverNow } from '~/lib/clock'
import { parseEntityId } from '~/lib/geo'
import { usePanelStore } from '~/lib/store'
import type { ConnectionStatus } from '~/lib/ws-client'

const COLORS: Record<ConnectionStatus, string> = {
  live: '#16a34a',
  syncing: '#eab308',
  connecting: '#3b82f6',
  offline: '#dc2626',
}

/** Connection state, gateway pod, viewport counters, active rides and event age. */
export function StatusBar() {
  const connection = usePanelStore((state) => state.connection)
  const positions = usePanelStore((state) => state.positions)
  const rides = usePanelStore((state) => state.rides)
  const [now, setNow] = useState(() => serverNow())

  useEffect(() => {
    const timer = setInterval(() => setNow(serverNow()), 1000)
    return () => clearInterval(timer)
  }, [])

  const counts = useMemo(() => {
    let drivers = 0
    let passengers = 0
    for (const id of Object.keys(positions)) {
      try {
        if (parseEntityId(id).kind === 'driver') drivers += 1
        else passengers += 1
      } catch {
        // Ignore malformed ids (the gateway contract does not produce them).
      }
    }
    return { drivers, passengers }
  }, [positions])

  const age = connection.lastEventAt
    ? Math.max(0, Math.floor((now - connection.lastEventAt) / 1000))
    : null

  return (
    <footer
      style={{
        display: 'flex',
        flexWrap: 'wrap',
        gap: 12,
        alignItems: 'center',
        padding: '8px 12px',
        borderTop: '1px solid #e5e7eb',
        fontSize: 11,
        color: '#475569',
      }}
    >
      <span style={{ display: 'inline-flex', alignItems: 'center', gap: 5 }}>
        <span
          aria-hidden
          style={{ width: 8, height: 8, borderRadius: '50%', background: COLORS[connection.status] }}
        />
        <strong style={{ color: COLORS[connection.status] }}>{connection.status}</strong>
      </span>
      <span>pod: {connection.pod ?? '—'}</span>
      <span>cars: {counts.drivers}</span>
      <span>passengers: {counts.passengers}</span>
      <span>active rides: {Object.keys(rides).length}</span>
      <span>last event: {age === null ? '—' : `${age}s`}</span>
    </footer>
  )
}