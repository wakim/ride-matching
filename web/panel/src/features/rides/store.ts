import { create } from 'zustand'
import type { LatLng, Phase, RideMode } from '~/lib/contracts'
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
  /** Last successful submit for this key, kept so the operator can resend it. */
  lastRequest?: { rideId: string; status: number }
}

/** Car clicked on the map: the overlay draws its ride and the routes. */
export interface CarFocus {
  driverId: number
  rideId: string
  phase: Phase
  /** Car position used for the current car route (throttles refetches). */
  routeOrigin?: LatLng
  /** Target of the current car route; a phase change invalidates it. */
  routeTarget?: LatLng
  /** OSRM route from the car to the next target (pickup or destination). */
  carRoute?: RoutePreview
  /** OSRM route of the whole ride (pickup → destination). */
  rideRoute?: RoutePreview
  /** Last OSRM failure, shown in the follow chip. */
  routeError?: string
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
  /** Driver the map camera follows (offer card button or a click on the car). */
  followDriverId: number | null
  /** Ride detail shown after clicking a car that is on a ride. */
  focusedCar: CarFocus | null
  startRequesting: () => void
  stopRequesting: () => void
  selectPassenger: (passengerId: number, pickup: LatLng, key?: string) => void
  setDestination: (dest: LatLng) => void
  setRoute: (route: RoutePreview) => void
  setRouteError: (reason?: string) => void
  clearSelection: () => void
  /** Records the HTTP status of the last submit so the card can label 201 vs 200. */
  markRequestResult: (rideId: string, status: number) => void
  /** Rotates the selection key ("New request"): the next submit creates another ride. */
  rotateIdempotencyKey: () => void
  markRequested: (rideId: string) => void
  addPending: (rideId: string, since: number) => void
  removePending: (rideId: string) => void
  setDefaultMode: (mode: RideMode) => void
  highlightRide: (rideId: string | null) => void
  /** Starts following `driverId`, or stops when it is already the followed driver. */
  toggleFollowDriver: (driverId: number) => void
  stopFollowing: () => void
  /** Focuses a car on a ride: follows it and shows both routes. */
  focusCar: (driverId: number, rideId: string, phase: Phase) => void
  /** Clears the car focus and its follow. */
  clearCarFocus: () => void
  /** Updates the focused phase from the ride status (the position may not carry it). */
  setFocusedPhase: (rideId: string, phase: Phase) => void
  beginCarRoute: (rideId: string, origin: LatLng, target: LatLng) => void
  setCarRoute: (rideId: string, origin: LatLng, target: LatLng, route: RoutePreview) => void
  setRideRoute: (rideId: string, route: RoutePreview) => void
  setCarRouteError: (rideId: string, reason: string) => void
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
  followDriverId: null,
  focusedCar: null,

  startRequesting: () => {
    // A follow would keep moving the camera while the user picks a passenger.
    set({
      requesting: true,
      followDriverId: null,
      highlightedDriverId: null,
      focusedCar: null,
    })
  },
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

  markRequestResult: (rideId, status) =>
    set((state) =>
      state.selection ? { selection: { ...state.selection, lastRequest: { rideId, status } } } : state,
    ),

  rotateIdempotencyKey: () =>
    set((state) =>
      state.selection
        ? {
            selection: {
              ...state.selection,
              idempotencyKey: crypto.randomUUID(),
              lastRequest: undefined,
            },
          }
        : state,
    ),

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

  toggleFollowDriver: (driverId) => {
    set((state) =>
      state.followDriverId === driverId
        ? { followDriverId: null, highlightedDriverId: null }
        : { followDriverId: driverId, highlightedDriverId: driverId },
    )
  },

  stopFollowing: () => {
    set({ followDriverId: null, highlightedDriverId: null })
  },

  focusCar: (driverId, rideId, phase) => {
    set({
      // A ride highlighted in the sidebar would also refit the map.
      highlightedRideId: null,
      followDriverId: driverId,
      highlightedDriverId: driverId,
      focusedCar: { driverId, rideId, phase },
    })
  },

  clearCarFocus: () => {
    set({ focusedCar: null, followDriverId: null, highlightedDriverId: null })
  },

  setFocusedPhase: (rideId, phase) =>
    set((state) =>
      state.focusedCar?.rideId === rideId && state.focusedCar.phase !== phase
        ? { focusedCar: { ...state.focusedCar, phase } }
        : state,
    ),

  beginCarRoute: (rideId, origin, target) =>
    set((state) =>
      state.focusedCar?.rideId === rideId
        ? {
            focusedCar: {
              ...state.focusedCar,
              routeOrigin: origin,
              routeTarget: target,
              routeError: undefined,
            },
          }
        : state,
    ),

  setCarRoute: (rideId, origin, target, carRoute) =>
    set((state) =>
      state.focusedCar?.rideId === rideId
        ? {
            focusedCar: {
              ...state.focusedCar,
              routeOrigin: origin,
              routeTarget: target,
              carRoute,
              routeError: undefined,
            },
          }
        : state,
    ),

  setRideRoute: (rideId, rideRoute) =>
    set((state) =>
      state.focusedCar?.rideId === rideId ? { focusedCar: { ...state.focusedCar, rideRoute } } : state,
    ),

  setCarRouteError: (rideId, routeError) =>
    set((state) =>
      state.focusedCar?.rideId === rideId ? { focusedCar: { ...state.focusedCar, routeError } } : state,
    ),
}))