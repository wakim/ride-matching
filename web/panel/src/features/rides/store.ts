import { create } from 'zustand'
import type { LatLng, RideMode } from '~/lib/contracts'
import { haversine } from '~/lib/geo'

export type SelectionPhase = 'passenger' | 'dest' | 'confirm'

export interface RideSelection {
  passengerId: number
  pickup: LatLng
  dest?: LatLng
  distanceM?: number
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
  startRequesting: () => void
  stopRequesting: () => void
  selectPassenger: (passengerId: number, pickup: LatLng, key?: string) => void
  setDestination: (dest: LatLng) => void
  clearSelection: () => void
  markRequested: (rideId: string) => void
  addPending: (rideId: string, since: number) => void
  removePending: (rideId: string) => void
  setDefaultMode: (mode: RideMode) => void
  highlightRide: (rideId: string | null) => void
}

const DEFAULT_MODE_KEY = 'rm:panel:default-ride-mode'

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
  return { passengerId, pickup, idempotencyKey, phase: 'dest' }
}

export const useRidesFeatureStore = create<RidesFeatureState>((set) => ({
  requesting: false,
  selection: null,
  pending: {},
  requestedRideIds: [],
  defaultMode: readDefaultMode(),
  highlightedRideId: null,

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
      if (!selection || selection.phase !== 'dest') return state
      return {
        selection: {
          ...selection,
          dest,
          distanceM: haversine(selection.pickup, dest),
          phase: 'confirm',
        },
      }
    }),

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
}))