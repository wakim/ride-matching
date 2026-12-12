import type { ReactNode } from 'react'
import {
  createRootRoute,
  HeadContent,
  Outlet,
  Scripts,
} from '@tanstack/react-router'
import { Toaster } from '~/components/ui/sonner'
import { GatewayProvider } from '~/lib/gateway-provider'
import { PublicConfigProvider } from '~/lib/public-config'
import { themeInitScript } from '~/lib/theme'
import { getPublicConfig } from '~/server/functions'
import '~/styles.css'

export const Route = createRootRoute({
  loader: async () => ({ publicConfig: await getPublicConfig() }),
  head: () => ({
    meta: [
      { charSet: 'utf-8' },
      { name: 'viewport', content: 'width=device-width, initial-scale=1' },
      { title: 'ride-matching · painel' },
    ],
    scripts: [{ children: themeInitScript }],
  }),
  component: RootComponent,
})

function RootComponent() {
  const { publicConfig } = Route.useLoaderData()
  return (
    <PublicConfigProvider value={publicConfig}>
      <GatewayProvider>
        <RootDocument>
          <Outlet />
          <Toaster position="bottom-right" richColors />
        </RootDocument>
      </GatewayProvider>
    </PublicConfigProvider>
  )
}

function RootDocument({ children }: Readonly<{ children: ReactNode }>) {
  return (
    <html lang="pt-BR">
      <head>
        <HeadContent />
      </head>
      <body className="overflow-hidden bg-background font-sans text-foreground antialiased">
        {children}
        <Scripts />
      </body>
    </html>
  )
}
