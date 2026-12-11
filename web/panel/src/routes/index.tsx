import { createFileRoute } from '@tanstack/react-router'
import { Sidebar } from '~/components/Sidebar'
import { StatusBar } from '~/components/StatusBar'
import { MapView } from '~/map/MapView'
import { MapProvider } from '~/map/map-context'

export const Route = createFileRoute('/')({
  component: PanelPage,
})

function PanelPage() {
  return (
    <MapProvider>
      <main style={{ display: 'flex', height: '100vh', width: '100vw' }}>
        <div style={{ flex: 1, minWidth: 0 }}>
          <MapView />
        </div>
        <aside
          style={{
            width: 420,
            flexShrink: 0,
            display: 'flex',
            flexDirection: 'column',
            background: '#fff',
            borderLeft: '1px solid #e5e7eb',
          }}
        >
          <Sidebar />
          <StatusBar />
        </aside>
      </main>
    </MapProvider>
  )
}