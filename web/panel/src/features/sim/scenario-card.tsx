import { useRef, useState } from 'react'
import { Copy, Play, Square } from 'lucide-react'
import { toast } from 'sonner'
import { Badge } from '~/components/ui/badge'
import { Button } from '~/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '~/components/ui/card'
import { formatOffset } from './format'
import { putSimConfig } from './server'
import {
  runScenario,
  type LogLevel,
  type PanelStoreApi,
  type RunResult,
  type Scenario,
  type StepLog,
  type Verdict,
} from './scenarios/engine'

const LEVEL_CLASS: Record<LogLevel, string> = {
  info: 'text-muted-foreground',
  ok: 'text-success',
  warn: 'text-warning',
  fail: 'text-destructive',
}

const VERDICT_CLASS: Record<Verdict, string> = {
  pass: 'border-success text-success',
  fail: 'border-destructive text-destructive',
  inconclusive: 'border-warning text-warning',
}

interface ScenarioCardProps {
  scenario: Scenario
  disabled: boolean
  store: PanelStoreApi
  onStart: (id: string) => void
  onFinish: (id: string) => void
}

/** One scenario: description, expected result, Run/Stop, live log and verdict. */
export function ScenarioCard({ scenario, disabled, store, onStart, onFinish }: ScenarioCardProps) {
  const [running, setRunning] = useState(false)
  const [logs, setLogs] = useState<StepLog[]>([])
  const [result, setResult] = useState<RunResult | null>(null)
  const [iterations, setIterations] = useState(5)
  const controllerRef = useRef<AbortController | null>(null)

  async function run(): Promise<void> {
    if (running || disabled) return
    const controller = new AbortController()
    controllerRef.current = controller
    setRunning(true)
    setLogs([])
    setResult(null)
    onStart(scenario.id)
    try {
      const outcome = await runScenario(scenario, store, controller.signal, {
        iterations,
        onLog: (entry) => setLogs((current) => [...current, entry]),
      })
      setResult(outcome)
    } finally {
      controllerRef.current = null
      setRunning(false)
      onFinish(scenario.id)
    }
  }

  function stop(): void {
    controllerRef.current?.abort()
  }

  async function copyLog(): Promise<void> {
    if (!result) return
    try {
      await navigator.clipboard.writeText(
        JSON.stringify(
          {
            scenario: scenario.id,
            verdict: result.verdict,
            logs: result.logs,
            events: result.events,
          },
          null,
          2,
        ),
      )
      toast.success('Log copied as JSON')
    } catch {
      toast.error('Clipboard unavailable')
    }
  }

  async function reduceFleet(): Promise<void> {
    const outcome = await putSimConfig({ data: { active_drivers: 20 } })
    if (outcome.ok) {
      toast.success('20 cars active. Wait 35 s for the deactivated cars to go stale, then run again.')
    } else {
      toast.error(outcome.message)
    }
  }

  const verdict = result?.verdict

  return (
    <Card className="gap-3 py-4">
      <CardHeader className="px-4">
        <div className="flex items-center justify-between gap-2">
          <CardTitle className="text-sm">{scenario.title}</CardTitle>
          {verdict && (
            <Badge variant="outline" className={VERDICT_CLASS[verdict]}>
              {verdict}
            </Badge>
          )}
        </div>
        <CardDescription className="text-[11px]">{scenario.description}</CardDescription>
        <p className="text-[11px] text-muted-foreground">
          <span className="font-medium text-foreground">Expected:</span> {scenario.expected}
        </p>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 px-4">
        <div className="flex flex-wrap items-center gap-2">
          {running ? (
            <Button size="sm" variant="outline" onClick={stop}>
              <Square /> Stop
            </Button>
          ) : (
            <Button size="sm" disabled={disabled} onClick={() => void run()}>
              <Play /> Run
            </Button>
          )}
          {scenario.id === 'accept-at-edge' && (
            <label className="flex items-center gap-1.5 text-[11px] text-muted-foreground">
              repetitions
              <input
                type="number"
                min={1}
                max={10}
                value={iterations}
                disabled={running}
                onChange={(event) =>
                  setIterations(Math.max(1, Math.min(10, event.target.valueAsNumber || 1)))
                }
                className="h-7 w-14 rounded-md border bg-background px-2 text-right text-xs tabular-nums"
              />
            </label>
          )}
          {result && (
            <Button size="xs" variant="ghost" className="ml-auto" onClick={() => void copyLog()}>
              <Copy /> copy log
            </Button>
          )}
        </div>

        {result?.reason === 'precondition' &&
          (scenario.id === 'two-requests' || scenario.id === 'pause-worker') && (
          <Button
            size="xs"
            variant="secondary"
            className="self-start"
            onClick={() => void reduceFleet()}
          >
            Reduce to 20 cars and try
          </Button>
        )}

        {logs.length > 0 && (
          <ol className="max-h-64 overflow-auto rounded-md border bg-muted/30 p-2 font-mono text-[10px] leading-relaxed">
            {logs.map((entry, index) => (
              <li key={index} className="flex gap-2">
                <span className="w-12 shrink-0 text-right text-muted-foreground">
                  {formatOffset(entry.at)}
                </span>
                <span className={LEVEL_CLASS[entry.level]}>{entry.msg}</span>
              </li>
            ))}
          </ol>
        )}
      </CardContent>
    </Card>
  )
}