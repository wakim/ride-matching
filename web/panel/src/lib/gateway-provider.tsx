import { createContext, useContext, useEffect, useState, type ReactNode } from 'react'
import { getSnapshot } from '~/server/functions'
import { usePublicConfig } from './public-config'
import { usePanelStore } from './store'
import { GatewayClient } from './ws-client'

const GatewayContext = createContext<GatewayClient | null>(null)

/** Owns the GatewayClient lifecycle: connect on mount, close on unmount. */
export function GatewayProvider({ children }: { children: ReactNode }) {
  const { gatewayWsUrl } = usePublicConfig()
  const [client, setClient] = useState<GatewayClient | null>(null)

  useEffect(() => {
    const instance = new GatewayClient({
      url: gatewayWsUrl,
      getViewport: () => usePanelStore.getState().viewport,
      fetchSnapshot: () => getSnapshot(),
      onHello: (hello) => usePanelStore.getState().onHello(hello),
      onPositions: (message) => usePanelStore.getState().applyPositions(message),
      onSnapshot: (snapshot, buffered) =>
        usePanelStore.getState().applySnapshot(snapshot, buffered),
      onEvent: (event) => usePanelStore.getState().applyEvent(event),
      onStatus: (status) => usePanelStore.getState().setStatus(status),
    })
    setClient(instance)
    instance.connect()
    return () => {
      instance.close()
      setClient(null)
    }
  }, [gatewayWsUrl])

  return <GatewayContext.Provider value={client}>{children}</GatewayContext.Provider>
}

/** The active GatewayClient, or `null` until the client-side effect has run. */
export function useGatewayClient(): GatewayClient | null {
  return useContext(GatewayContext)
}