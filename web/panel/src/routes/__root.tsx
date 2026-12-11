import type { ReactNode } from 'react'
import {
  createRootRoute,
  HeadContent,
  Outlet,
  Scripts,
} from '@tanstack/react-router'
import { Toaster } from 'sonner'
import { GatewayProvider } from '~/lib/gateway-provider'
import { PublicConfigProvider } from '~/lib/public-config'
import { getPublicConfig } from '~/server/functions'

export const Route = createRootRoute({
  loader: async () => ({ publicConfig: await getPublicConfig() }),
  head: () => ({
    meta: [
      { charSet: 'utf-8' },
      { name: 'viewport', content: 'width=device-width, initial-scale=1' },
      { title: 'ride-matching · painel' },
    ],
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
      <body style={{ margin: 0, fontFamily: 'system-ui, sans-serif', overflow: 'hidden' }}>
        {children}
        <Scripts />
      </body>
    </html>
  )
}