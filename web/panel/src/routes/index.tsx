import { createFileRoute } from '@tanstack/react-router'
import { Sidebar } from '~/components/Sidebar'
import { StatusBar } from '~/components/StatusBar'
import { MapOverlay } from '~/features/rides/map-overlay'
import { MapView } from '~/map/MapView'
import { MapProvider } from '~/map/map-context'

export const Route = createFileRoute('/')({
  component: PanelPage,
})

function PanelPage() {
  return (
    <MapProvider>
      <MapOverlay />
      <main className="flex h-dvh w-screen overflow-hidden bg-background">
        <div className="min-w-0 flex-1">
          <MapView />
        </div>
        <aside className="flex w-[420px] shrink-0 flex-col border-l bg-card">
          <Sidebar />
          <StatusBar />
        </aside>
      </main>
    </MapProvider>
  )
}
