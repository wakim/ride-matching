import { useMemo, useState } from 'react'
import { subscribeRideEvents, usePanelStore } from '~/lib/store'
import { ChaosCards } from './chaos'
import { FaultsCard } from './faults-card'
import { InvariantPanel } from './invariant-panel'
import { ScenarioCard } from './scenario-card'
import { SCENARIOS } from './scenarios'
import type { PanelStoreApi } from './scenarios/engine'

/** Tests tab: invariant banner, one scenario at a time and the chaos commands. */
export function TestsTab() {
  const [runningId, setRunningId] = useState<string | null>(null)

  const store = useMemo<PanelStoreApi>(
    () => ({
      getState: () => usePanelStore.getState(),
      subscribe: (listener) => usePanelStore.subscribe(listener),
      subscribeEvents: subscribeRideEvents,
    }),
    [],
  )

  return (
    <div className="flex flex-col gap-4">
      <InvariantPanel />
      <div className="flex flex-col gap-2">
        <h2 className="text-sm font-semibold">Scenarios</h2>
        <p className="text-[11px] text-muted-foreground">
          One at a time. Scenarios create real rides and cancel them at the end.
        </p>
        {SCENARIOS.map((scenario) => (
          <ScenarioCard
            key={scenario.id}
            scenario={scenario}
            store={store}
            disabled={runningId !== null && runningId !== scenario.id}
            onStart={setRunningId}
            onFinish={(id) => setRunningId((current) => (current === id ? null : current))}
          />
        ))}
      </div>
      <FaultsCard />
      <ChaosCards />
    </div>
  )
}