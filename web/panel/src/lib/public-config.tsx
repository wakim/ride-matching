import { createContext, useContext, type ReactNode } from 'react'

export interface PublicConfig {
  /** Public gateway URL: the browser connects here (port-forward on localhost). */
  gatewayWsUrl: string
}

const PublicConfigContext = createContext<PublicConfig | null>(null)

export function PublicConfigProvider({
  value,
  children,
}: {
  value: PublicConfig
  children: ReactNode
}) {
  return <PublicConfigContext.Provider value={value}>{children}</PublicConfigContext.Provider>
}

export function usePublicConfig(): PublicConfig {
  const value = useContext(PublicConfigContext)
  if (!value) throw new Error('PublicConfigProvider is missing')
  return value
}