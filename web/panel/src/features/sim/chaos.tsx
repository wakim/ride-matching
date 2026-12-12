import { Copy } from 'lucide-react'
import { toast } from 'sonner'
import { Button } from '~/components/ui/button'
import { Card, CardContent } from '~/components/ui/card'

interface ChaosCommand {
  command: string
  effect: string
  observe: string
}

/** Targets from Q01 (CHANGES.md C26); the panel only displays them. */
const CHAOS: ChaosCommand[] = [
  {
    command: 'make chaos-valkey',
    effect:
      'Restarts Valkey: it loses locks, GEO, trip:*, sim:config, ride:*:mode and debug:pause_until_ms.',
    observe:
      'Cars disappear from matching for ~2 s (GEO rebuilt); in-progress rides finish (trips recreated); SimConfig returns to the env-var defaults.',
  },
  {
    command: 'make chaos-worker',
    effect: 'Kills a worker pod.',
    observe:
      'Workflows continue in another pod; in-flight offers/accepts complete through retries.',
  },
  {
    command: 'make chaos-relay',
    effect: 'Kills the relay leader.',
    observe:
      'Another pod takes over the advisory lock; events may arrive duplicated at the gateway (dedupe by event_id) but none are lost.',
  },
]

async function copy(command: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(command)
    toast.success('Command copied: ' + command)
  } catch {
    toast.error('Clipboard unavailable')
  }
}

/** Chaos commands with a copy button, their effect and what to observe. */
export function ChaosCards() {
  return (
    <div className="flex flex-col gap-2">
      <h2 className="text-sm font-semibold">Chaos</h2>
      <p className="text-[11px] text-muted-foreground">
        Commands from Q01 (CHANGES.md C26). The panel only displays them: run them in a terminal.
      </p>
      {CHAOS.map((item) => (
        <Card key={item.command} className="gap-2 py-3">
          <CardContent className="flex flex-col gap-1.5 px-4 text-xs">
            <div className="flex items-center justify-between gap-2">
              <code className="font-mono text-[11px]">{item.command}</code>
              <Button
                size="icon-xs"
                variant="outline"
                title="Copy command"
                onClick={() => void copy(item.command)}
              >
                <Copy />
              </Button>
            </div>
            <p>
              <span className="font-medium">Effect:</span> {item.effect}
            </p>
            <p className="text-muted-foreground">
              <span className="font-medium text-foreground">Observe:</span> {item.observe}
            </p>
          </CardContent>
        </Card>
      ))}
    </div>
  )
}