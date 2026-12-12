import { useState } from 'react'
import { ScrollArea } from '~/components/ui/scroll-area'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '~/components/ui/tabs'
import { ThemeToggle } from '~/components/theme-toggle'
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

  return (
    <Tabs
      value={active}
      onValueChange={setActive}
      className="flex min-h-0 flex-1 flex-col gap-0"
    >
      <nav aria-label="Painel" className="flex shrink-0 items-center gap-1 border-b pr-1.5 pl-2">
        <TabsList className="h-10 min-w-0 flex-1 justify-start gap-1 rounded-none bg-transparent p-0">
          {TABS.map((tab) => (
            <TabsTrigger
              key={tab.id}
              value={tab.id}
              className="h-10 flex-none rounded-none border-b-2 border-transparent px-3 data-[state=active]:border-primary data-[state=active]:bg-transparent data-[state=active]:text-foreground data-[state=active]:shadow-none"
            >
              {tab.label}
            </TabsTrigger>
          ))}
        </TabsList>
        <ThemeToggle />
      </nav>
      {TABS.map((tab) => (
        <TabsContent
          key={tab.id}
          value={tab.id}
          className="min-h-0 flex-1"
          data-testid={`tab-${tab.id}`}
        >
          <ScrollArea className="h-full">
            <div className="p-4">
              <tab.Component />
            </div>
          </ScrollArea>
        </TabsContent>
      ))}
    </Tabs>
  )
}
