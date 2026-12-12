import { create } from 'zustand'
import type { LatLng, RideMode } from '~/lib/contracts'
import { haversine } from '~/lib/geo'
import type { RoutePreview } from '~/lib/route'

export type SelectionPhase = 'passenger' | 'dest' | 'confirm'
export type RouteStatus = 'idle' | 'loading' | 'ready' | 'error'

export interface RideSelection {
  passengerId: number
  pickup: LatLng
  dest?: LatLng
  distanceM?: number
  /** OSRM preview for pickup→dest; absent while loading or when OSRM fails. */
  route?: RoutePreview
  routeStatus: RouteStatus
  /** Why the last OSRM preview failed; shown in the card. */
  routeError?: string
  /** Created once per selection and reused on every retry of that request. */
  idempotencyKey: string
  phase: SelectionPhase
}

export interface RidesFeatureState {
  /** True after "Request ride": waiting for a passenger click on the map. */
  requesting: boolean
  selection: RideSelection | null
  pending: Record<string, { since: number }>
  requestedRideIds: string[]
  defaultMode: RideMode
  highlightedRideId: string | null
  /** Driver focused from an offer card; the map draws a highlight ring on it. */
  highlightedDriverId: number | null
  startRequesting: () => void
  stopRequesting: () => void
  selectPassenger: (passengerId: number, pickup: LatLng, key?: string) => void
  setDestination: (dest: LatLng) => void
  setRoute: (route: RoutePreview) => void
  setRouteError: (reason?: string) => void
  clearSelection: () => void
  markRequested: (rideId: string) => void
  addPending: (rideId: string, since: number) => void
  removePending: (rideId: string) => void
  setDefaultMode: (mode: RideMode) => void
  highlightRide: (rideId: string | null) => void
  highlightDriver: (driverId: number | null) => void
}

const DEFAULT_MODE_KEY = 'rm:panel:default-ride-mode'

/** How long an offer-card driver stays highlighted before the halo clears. */
export const DRIVER_HIGHLIGHT_MS = 5000

let driverHighlightTimer: ReturnType<typeof setTimeout> | undefined

function readDefaultMode(): RideMode {
  try {
    if (typeof localStorage === 'undefined') return 'auto'
    return localStorage.getItem(DEFAULT_MODE_KEY) === 'manual' ? 'manual' : 'auto'
  } catch {
    return 'auto'
  }
}

function persistDefaultMode(mode: RideMode): void {
  try {
    localStorage.setItem(DEFAULT_MODE_KEY, mode)
  } catch {
    // Storage disabled (private mode): keep the value in memory only.
  }
}

/** Pure: one selection owns exactly one idempotency key. */
export function newSelection(
  passengerId: number,
  pickup: LatLng,
  idempotencyKey: string,
): RideSelection {
  return { passengerId, pickup, idempotencyKey, phase: 'dest', routeStatus: 'idle' }
}

export const useRidesFeatureStore = create<RidesFeatureState>((set) => ({
  requesting: false,
  selection: null,
  pending: {},
  requestedRideIds: [],
  defaultMode: readDefaultMode(),
  highlightedRideId: null,
  highlightedDriverId: null,

  startRequesting: () => set({ requesting: true }),
  stopRequesting: () => set({ requesting: false }),

  selectPassenger: (passengerId, pickup, key) =>
    set({
      requesting: false,
      selection: newSelection(passengerId, pickup, key ?? crypto.randomUUID()),
    }),

  setDestination: (dest) =>
    set((state) => {
      const selection = state.selection
      if (!selection || (selection.phase !== 'dest' && selection.phase !== 'confirm')) return state
      return {
        selection: {
          ...selection,
          dest,
          distanceM: haversine(selection.pickup, dest),
          route: undefined,
          routeStatus: 'loading',
          routeError: undefined,
          phase: 'confirm',
        },
      }
    }),

  setRoute: (route) =>
    set((state) =>
      state.selection
        ? {
            selection: {
              ...state.selection,
              route,
              routeStatus: 'ready',
              routeError: undefined,
            },
          }
        : state,
    ),

  setRouteError: (reason) =>
    set((state) =>
      state.selection
        ? {
            selection: {
              ...state.selection,
              route: undefined,
              routeStatus: 'error',
              routeError: reason,
            },
          }
        : state,
    ),

  clearSelection: () => set({ selection: null }),

  markRequested: (rideId) =>
    set((state) =>
      state.requestedRideIds.includes(rideId)
        ? state
        : { requestedRideIds: [...state.requestedRideIds, rideId] },
    ),

  addPending: (rideId, since) =>
    set((state) => ({ pending: { ...state.pending, [rideId]: { since } } })),

  removePending: (rideId) =>
    set((state) => {
      const pending = { ...state.pending }
      delete pending[rideId]
      return { pending }
    }),

  setDefaultMode: (mode) => {
    persistDefaultMode(mode)
    set({ defaultMode: mode })
  },

  highlightRide: (highlightedRideId) => set({ highlightedRideId }),

  highlightDriver: (highlightedDriverId) => {
    clearTimeout(driverHighlightTimer)
    driverHighlightTimer = undefined
    if (highlightedDriverId !== null) {
      driverHighlightTimer = setTimeout(() => {
        driverHighlightTimer = undefined
        useRidesFeatureStore.setState({ highlightedDriverId: null })
      }, DRIVER_HIGHLIGHT_MS)
    }
    set({ highlightedDriverId })
  },
}))