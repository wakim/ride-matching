import {
  createContext,
  useCallback,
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

  // Stable identities: they only touch refs and setState. MapView's effect
  // depends on them, so recreating them on every map change would tear the
  // map down and rebuild it in a loop.
  const registerEntityClick = useCallback((handler: EntityClickHandler) => {
    entityHandlers.current.add(handler)
    return () => entityHandlers.current.delete(handler)
  }, [])
  const registerMapClick = useCallback((handler: MapClickHandler) => {
    mapHandlers.current.add(handler)
    return () => mapHandlers.current.delete(handler)
  }, [])
  const emitEntityClick = useCallback((event: EntityClickEvent) => {
    for (const handler of entityHandlers.current) handler(event)
  }, [])
  const emitMapClick = useCallback((lngLat: LatLng) => {
    for (const handler of mapHandlers.current) handler(lngLat)
  }, [])

  const value = useMemo<MapContextValue>(
    () => ({
      map,
      setMap,
      registerEntityClick,
      registerMapClick,
      emitEntityClick,
      emitMapClick,
    }),
    [map, registerEntityClick, registerMapClick, emitEntityClick, emitMapClick],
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