import { SimConfigForm } from './sim-config-form'
import { SimStatsPanel } from './sim-stats'

/** Simulator tab: SimConfig form/shortcuts and per-pod stats. */
export function SimTab() {
  return (
    <div className="flex flex-col gap-4">
      <SimConfigForm />
      <SimStatsPanel />
    </div>
  )
}