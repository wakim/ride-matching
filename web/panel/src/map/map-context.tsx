import {
  createContext,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from 'react'
import type { Map as MapLibreMap } from 'maplibre-gl'
import type { LatLng } from '~/lib/contracts'

export interface EntityClickEvent {
  id: string
  kind: 'driver' | 'passenger'
  num: number
  lngLat: LatLng
}

type EntityClickHandler = (event: EntityClickEvent) => void
type MapClickHandler = (lngLat: LatLng) => void

interface MapContextValue {
  map: MapLibreMap | null
  setMap: (map: MapLibreMap | null) => void
  registerEntityClick: (handler: EntityClickHandler) => () => void
  registerMapClick: (handler: MapClickHandler) => () => void
  emitEntityClick: (event: EntityClickEvent) => void
  emitMapClick: (lngLat: LatLng) => void
}

const MapContext = createContext<MapContextValue | null>(null)

export function MapProvider({ children }: { children: ReactNode }) {
  const [map, setMap] = useState<MapLibreMap | null>(null)
  const entityHandlers = useRef(new Set<EntityClickHandler>())
  const mapHandlers = useRef(new Set<MapClickHandler>())

  const value = useMemo<MapContextValue>(
    () => ({
      map,
      setMap,
      registerEntityClick: (handler) => {
        entityHandlers.current.add(handler)
        return () => entityHandlers.current.delete(handler)
      },
      registerMapClick: (handler) => {
        mapHandlers.current.add(handler)
        return () => mapHandlers.current.delete(handler)
      },
      emitEntityClick: (event) => {
        for (const handler of entityHandlers.current) handler(event)
      },
      emitMapClick: (lngLat) => {
        for (const handler of mapHandlers.current) handler(lngLat)
      },
    }),
    [map],
  )

  return <MapContext.Provider value={value}>{children}</MapContext.Provider>
}

/** Internal bridge used by MapView and available to features that need the map. */
export function useMapContext(): MapContextValue {
  const value = useContext(MapContext)
  if (!value) throw new Error('MapProvider is missing')
  return value
}

/** The MapLibre instance, or `null` before the client-only map mounts. */
export function useMapInstance(): MapLibreMap | null {
  return useMapContext().map
}

/** Registers a handler for clicks on car/passenger circles. */
export function useEntityClick(handler: EntityClickHandler): void {
  const { registerEntityClick } = useMapContext()
  useEffect(() => registerEntityClick(handler), [registerEntityClick, handler])
}

/** Registers a handler for clicks outside cars/passengers. */
export function useMapClick(handler: MapClickHandler): void {
  const { registerMapClick } = useMapContext()
  useEffect(() => registerMapClick(handler), [registerMapClick, handler])
}