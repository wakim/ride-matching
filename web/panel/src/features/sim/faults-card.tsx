import { useCallback, useEffect, useState } from 'react'
import { Bug, RotateCcw } from 'lucide-react'
import { toast } from 'sonner'
import { Badge } from '~/components/ui/badge'
import { Button } from '~/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '~/components/ui/card'
import type { FaultEntry, FaultKind, FaultsResponse } from '~/lib/contracts'
import type { ApiResult } from '~/lib/result'
import { clearFaults, getFaults, setFault } from './server'

/** TTL of every fault set from this card, in seconds. */
const TTL_S = 60

interface FaultPreset {
  label: string
  kind: FaultKind
  value_ms: number
  probability: number
}

/** Shortcuts from the task: latency on Postgres/Valkey and half the requests failing. */
const PRESETS: FaultPreset[] = [
  { label: 'Postgres 500 ms', kind: 'pg_latency', value_ms: 500, probability: 1 },
  { label: 'Postgres 2 s', kind: 'pg_latency', value_ms: 2000, probability: 1 },
  { label: 'Valkey 500 ms', kind: 'valkey_latency', value_ms: 500, probability: 1 },
  { label: 'Valkey 2 s', kind: 'valkey_latency', value_ms: 2000, probability: 1 },
  { label: 'HTTP errors 50%', kind: 'http_error', value_ms: 0, probability: 0.5 },
]

function sameFault(entry: FaultEntry, preset: FaultPreset): boolean {
  return (
    entry.kind === preset.kind &&
    entry.value_ms === preset.value_ms &&
    Math.abs(entry.probability - preset.probability) < 1e-9
  )
}

/** Fault injection card for the tests tab; talks to /v1/dev/faults. */
export function FaultsCard() {
  const [entries, setEntries] = useState<FaultEntry[]>([])
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [now, setNow] = useState(() => Date.now())

  const apply = useCallback((result: ApiResult<FaultsResponse>): void => {
    if (result.ok) {
      setEntries(result.data.faults)
      setError(null)
    } else {
      setError(result.message)
      toast.error(result.message)
    }
  }, [])

  const refresh = useCallback(async (): Promise<void> => {
    apply(await getFaults())
  }, [apply])

  useEffect(() => {
    void refresh()
    const ticker = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(ticker)
  }, [refresh])

  async function toggle(preset: FaultPreset): Promise<void> {
    if (busy) return
    setBusy(true)
    try {
      const active = entries.some((entry) => sameFault(entry, preset))
      apply(
        active
          ? await clearFaults({ data: { kind: preset.kind } })
          : await setFault({
              data: {
                kind: preset.kind,
                value_ms: preset.value_ms,
                probability: preset.probability,
                ttl_s: TTL_S,
              },
            }),
      )
    } finally {
      setBusy(false)
    }
  }

  async function reset(): Promise<void> {
    if (busy) return
    setBusy(true)
    try {
      apply(await clearFaults({ data: {} }))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card className="gap-3 py-4">
      <CardHeader className="px-4">
        <div className="flex items-center justify-between gap-2">
          <CardTitle className="flex items-center gap-2 text-sm">
            <Bug className="size-4" /> Fault injection
          </CardTitle>
          <Button size="xs" variant="ghost" disabled={busy} onClick={() => void reset()}>
            <RotateCcw /> Reset
          </Button>
        </div>
        <CardDescription className="text-[11px]">
          Affects only the Ride API pod serving the request; every fault expires after {TTL_S} s.
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 px-4">
        <div className="flex flex-wrap gap-1.5">
          {PRESETS.map((preset) => {
            const active = entries.some((entry) => sameFault(entry, preset))
            return (
              <Button
                key={preset.label}
                size="xs"
                variant={active ? 'default' : 'outline'}
                disabled={busy}
                onClick={() => void toggle(preset)}
              >
                {preset.label}
              </Button>
            )
          })}
        </div>
        {error && <p className="text-[11px] text-destructive">{error}</p>}
        {entries.length === 0 ? (
          <p className="text-[11px] text-muted-foreground">No active fault.</p>
        ) : (
          <ul className="flex flex-col gap-1 text-[11px]">
            {entries.map((entry) => {
              const remaining = Math.max(
                0,
                Math.ceil((Date.parse(entry.expires_at) - now) / 1000),
              )
              return (
                <li key={entry.kind} className="flex flex-wrap items-center gap-2">
                  <Badge variant="secondary">{entry.kind}</Badge>
                  <span className="tabular-nums">
                    {entry.value_ms > 0 ? `${entry.value_ms} ms` : 'immediate'} ·{' '}
                    {Math.round(entry.probability * 100)}%
                  </span>
                  <span className="text-muted-foreground">expires in {remaining} s</span>
                </li>
              )
            })}
          </ul>
        )}
      </CardContent>
    </Card>
  )
}
