import { useEffect, useMemo, useState } from 'react'
import { Badge } from '~/components/ui/badge'
import { Separator } from '~/components/ui/separator'
import { serverNow } from '~/lib/clock'
import { parseEntityId } from '~/lib/geo'
import { usePanelStore } from '~/lib/store'
import type { ConnectionStatus } from '~/lib/ws-client'

const STATUS_CLASS: Record<ConnectionStatus, string> = {
  live: 'bg-emerald-500',
  syncing: 'bg-amber-500',
  connecting: 'bg-blue-500',
  offline: 'bg-red-500',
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
    <footer className="flex flex-wrap items-center gap-x-3 gap-y-1 border-t px-3 py-2 text-[11px] text-muted-foreground">
      <Badge variant="outline" className="gap-1.5 px-1.5 py-0 text-[11px] font-semibold">
        <span
          aria-hidden
          className={`size-2 rounded-full ${STATUS_CLASS[connection.status]}`}
        />
        {connection.status}
      </Badge>
      <span>pod: {connection.pod ?? '—'}</span>
      <Separator orientation="vertical" className="h-3" />
      <span>cars: {counts.drivers}</span>
      <span>passengers: {counts.passengers}</span>
      <span>active rides: {Object.keys(rides).length}</span>
      <span>last event: {age === null ? '—' : `${age}s`}</span>
    </footer>
  )
}
