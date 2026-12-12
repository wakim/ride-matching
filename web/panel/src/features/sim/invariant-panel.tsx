import { useCallback, useEffect, useState } from 'react'
import { ShieldAlert, Trash2 } from 'lucide-react'
import { Badge } from '~/components/ui/badge'
import { Button } from '~/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '~/components/ui/card'
import { usePanelStore } from '~/lib/store'
import { formatClock } from './format'
import { checkInvariants, type InvariantViolation } from './invariants'

interface RecordedViolation extends InvariantViolation {
  firstSeen: number
  lastSeen: number
  active: boolean
  transient: boolean
}

/** A violation that disappeared in less than this is marked transient (event delay). */
const TRANSIENT_MS = 2000

/**
 * Invariant checker over the store (I1, I2, I3), re-evaluated on every change
 * with a 500 ms throttle. Violations stay recorded until "Clear".
 */
export function InvariantPanel() {
  const [records, setRecords] = useState<Record<string, RecordedViolation>>({})

  const evaluate = useCallback(() => {
    const current = checkInvariants(usePanelStore.getState())
    const now = Date.now()
    setRecords((previous) => {
      const next: Record<string, RecordedViolation> = {}
      for (const [key, record] of Object.entries(previous)) {
        next[key] = record.active
          ? {
              ...record,
              active: false,
              transient: record.lastSeen - record.firstSeen < TRANSIENT_MS,
            }
          : record
      }
      for (const violation of current) {
        const existing = next[violation.key]
        next[violation.key] = existing
          ? { ...existing, ...violation, active: true, lastSeen: now, transient: false }
          : { ...violation, firstSeen: now, lastSeen: now, active: true, transient: false }
      }
      return next
    })
  }, [])

  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | null = null
    let last = 0
    const unsubscribe = usePanelStore.subscribe(() => {
      if (timer) return
      timer = setTimeout(() => {
        timer = null
        last = Date.now()
        evaluate()
      }, Math.max(0, 500 - (Date.now() - last)))
    })
    evaluate()
    return () => {
      unsubscribe()
      if (timer) clearTimeout(timer)
    }
  }, [evaluate])

  const all = Object.values(records)
  const active = all.filter((record) => record.active)
  const history = all.filter((record) => !record.active)

  return (
    <Card className={active.length > 0 ? 'gap-3 border-destructive py-4' : 'gap-3 py-4'}>
      <CardHeader className="flex flex-row items-center justify-between gap-2 px-4">
        <CardTitle className="flex items-center gap-2 text-sm">
          <ShieldAlert className="size-4" /> Invariants (I1 · I2 · I3)
        </CardTitle>
        <Button
          size="xs"
          variant="ghost"
          disabled={all.length === 0}
          onClick={() => setRecords({})}
        >
          <Trash2 /> Clear
        </Button>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 px-4 text-[11px]">
        {all.length === 0 && (
          <p className="text-muted-foreground">No violation observed since the panel opened.</p>
        )}
        {active.length > 0 && (
          <div className="rounded-md border border-destructive bg-destructive/10 p-2 text-destructive">
            <p className="font-medium">Invariant violated right now</p>
            <ul className="mt-1 list-disc pl-4">
              {active.map((record) => (
                <li key={record.key}>
                  <span className="font-mono">{record.code}</span> · {record.message}{' '}
                  <span className="opacity-70">({formatClock(record.lastSeen)})</span>
                </li>
              ))}
            </ul>
          </div>
        )}
        {history.length > 0 && (
          <ul className="flex flex-col gap-1 text-muted-foreground">
            {history.map((record) => (
              <li key={record.key} className="flex flex-wrap items-center gap-1">
                <span className="font-mono">{record.code}</span> · {record.message}
                {record.transient && (
                  <Badge variant="secondary" className="px-1 py-0 text-[9px]">
                    transient
                  </Badge>
                )}
                <span className="text-[10px] opacity-70">({formatClock(record.firstSeen)})</span>
              </li>
            ))}
          </ul>
        )}
      </CardContent>
    </Card>
  )
}