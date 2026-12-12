import { useEffect, useMemo, useState } from 'react'
import { Activity, CarFront, Users } from 'lucide-react'
import { Badge } from '~/components/ui/badge'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '~/components/ui/card'
import type { SimStats } from '~/lib/contracts'
import { usePanelStore } from '~/lib/store'
import { formatDuration } from './format'
import { getSimStats } from './server'

interface PodEntry {
  stats: SimStats
  receivedAt: number
}

const STALE_MS = 30_000

/** Per-pod simulator stats (polled) plus the panel's own live counters. */
export function SimStatsPanel() {
  const [pods, setPods] = useState<Record<string, PodEntry>>({})
  const [error, setError] = useState<string | null>(null)
  const [now, setNow] = useState(() => Date.now())

  useEffect(() => {
    let cancelled = false
    let timer: ReturnType<typeof setTimeout> | undefined

    async function poll(): Promise<void> {
      const result = await getSimStats()
      if (cancelled) return
      if (result.ok) {
        const stats = result.data
        setPods((current) => ({
          ...current,
          [stats.pod]: { stats, receivedAt: Date.now() },
        }))
        setError(null)
      } else {
        setError(result.message)
      }
      timer = setTimeout(() => void poll(), 2000)
    }

    void poll()
    const ticker = setInterval(() => setNow(Date.now()), 1000)
    return () => {
      cancelled = true
      if (timer) clearTimeout(timer)
      clearInterval(ticker)
    }
  }, [])

  const entries = useMemo(
    () => Object.values(pods).sort((a, b) => a.stats.pod.localeCompare(b.stats.pod)),
    [pods],
  )
  const totals = useMemo(
    () =>
      entries.reduce(
        (acc, entry) => ({
          drivers: acc.drivers + entry.stats.drivers,
          passengers: acc.passengers + entry.stats.passengers,
          onTrip: acc.onTrip + entry.stats.on_trip,
          ticks: acc.ticks + entry.stats.ticks,
        }),
        { drivers: 0, passengers: 0, onTrip: 0, ticks: 0 },
      ),
    [entries],
  )

  const positions = usePanelStore((state) => state.positions)
  const rides = usePanelStore((state) => state.rides)
  const offers = usePanelStore((state) => state.offers)
  const live = useMemo(() => {
    let cars = 0
    let passengers = 0
    for (const id of Object.keys(positions)) {
      if (id.startsWith('driver:')) cars += 1
      else if (id.startsWith('passenger:')) passengers += 1
    }
    const byStatus: Record<string, number> = {}
    for (const ride of Object.values(rides)) {
      byStatus[ride.status] = (byStatus[ride.status] ?? 0) + 1
    }
    return { cars, passengers, byStatus, offers: Object.keys(offers).length }
  }, [positions, rides, offers])

  return (
    <div className="flex flex-col gap-3">
      <Card className="gap-3 py-4">
        <CardHeader className="px-4">
          <div className="flex items-center justify-between gap-2">
            <CardTitle className="flex items-center gap-2 text-sm">
              <Activity className="size-4" /> Simulator pods
            </CardTitle>
            <span className="text-[10px] text-muted-foreground">poll 2 s</span>
          </div>
          <CardDescription className="text-[11px]">
            Each call lands on one pod (ClusterIP); the table keeps the last response per pod.
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2 px-4">
          {error && <p className="text-[11px] text-destructive">{error}</p>}
          {entries.length === 0 ? (
            <p className="rounded-md border border-dashed px-3 py-4 text-center text-xs text-muted-foreground">
              Waiting for the first response…
            </p>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-left text-[11px] tabular-nums">
                <thead className="text-muted-foreground">
                  <tr>
                    <th className="py-1 pr-2 font-medium">pod</th>
                    <th className="py-1 pr-2 text-right font-medium">drivers</th>
                    <th className="py-1 pr-2 text-right font-medium">passengers</th>
                    <th className="py-1 pr-2 text-right font-medium">on_trip</th>
                    <th className="py-1 pr-2 text-right font-medium">ticks</th>
                    <th className="py-1 text-right font-medium">last tick</th>
                  </tr>
                </thead>
                <tbody>
                  {entries.map((entry) => {
                    const stale = now - entry.receivedAt > STALE_MS
                    return (
                      <tr key={entry.stats.pod} className={stale ? 'opacity-40' : undefined}>
                        <td className="py-0.5 pr-2 font-mono">
                          {entry.stats.pod}
                          {stale && (
                            <Badge variant="outline" className="ml-1 px-1 py-0 text-[9px]">
                              stale
                            </Badge>
                          )}
                        </td>
                        <td className="py-0.5 pr-2 text-right">{entry.stats.drivers}</td>
                        <td className="py-0.5 pr-2 text-right">{entry.stats.passengers}</td>
                        <td className="py-0.5 pr-2 text-right">{entry.stats.on_trip}</td>
                        <td className="py-0.5 pr-2 text-right">{entry.stats.ticks}</td>
                        <td className="py-0.5 text-right">
                          {formatDuration(now - entry.stats.last_tick_ms)} ago
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
                <tfoot
                  className="border-t text-muted-foreground"
                  title="Approximate: sums the last response of each pod. A restarted pod can be counted twice until its entry is 30 s old."
                >
                  <tr>
                    <td className="py-1 pr-2 font-medium">Σ (approx.)</td>
                    <td className="py-1 pr-2 text-right">{totals.drivers}</td>
                    <td className="py-1 pr-2 text-right">{totals.passengers}</td>
                    <td className="py-1 pr-2 text-right">{totals.onTrip}</td>
                    <td className="py-1 pr-2 text-right">{totals.ticks}</td>
                    <td className="py-1 text-right">—</td>
                  </tr>
                </tfoot>
              </table>
            </div>
          )}
        </CardContent>
      </Card>

      <Card className="gap-3 py-4">
        <CardHeader className="px-4">
          <CardTitle className="flex items-center gap-2 text-sm">
            <CarFront className="size-4" /> This panel
          </CardTitle>
          <CardDescription className="text-[11px]">
            Counters from the live store (viewport positions and ride events).
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-wrap items-center gap-2 px-4 text-[11px]">
          <Badge variant="outline">cars in viewport: {live.cars}</Badge>
          <Badge variant="outline">
            <Users /> passengers in viewport: {live.passengers}
          </Badge>
          <Badge variant="outline">pending offers: {live.offers}</Badge>
          {Object.entries(live.byStatus).map(([status, count]) => (
            <Badge key={status} variant="secondary">
              {status}: {count}
            </Badge>
          ))}
        </CardContent>
      </Card>
    </div>
  )
}