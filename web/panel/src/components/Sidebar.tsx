import { useState } from 'react'
import { OffersTab, RidesTab } from '~/features/rides'
import { SimTab, TestsTab } from '~/features/sim'

const TABS = [
  { id: 'rides', label: 'Rides', Component: RidesTab },
  { id: 'offers', label: 'Offers', Component: OffersTab },
  { id: 'sim', label: 'Simulator', Component: SimTab },
  { id: 'tests', label: 'Tests', Component: TestsTab },
] as const

/** Right sidebar with the four panel tabs; W02/W03 fill in the tab contents. */
export function Sidebar() {
  const [active, setActive] = useState<string>('rides')
  const Current = TABS.find((tab) => tab.id === active)?.Component ?? RidesTab

  return (
    <section style={{ display: 'flex', flexDirection: 'column', minHeight: 0, flex: 1 }}>
      <nav
        aria-label="Painel"
        style={{ display: 'flex', borderBottom: '1px solid #e5e7eb', flexShrink: 0 }}
      >
        {TABS.map((tab) => (
          <button
            key={tab.id}
            type="button"
            onClick={() => setActive(tab.id)}
            aria-pressed={active === tab.id}
            style={{
              flex: 1,
              padding: '10px 4px',
              fontSize: 12,
              border: 'none',
              cursor: 'pointer',
              background: active === tab.id ? '#0f172a' : '#f8fafc',
              color: active === tab.id ? 'white' : '#334155',
            }}
          >
            {tab.label}
          </button>
        ))}
      </nav>
      <div style={{ flex: 1, overflowY: 'auto', padding: 16 }} data-testid={`tab-${active}`}>
        <Current />
      </div>
    </section>
  )
}