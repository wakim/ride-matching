import { create } from 'zustand'
import { getRide } from '~/server/functions'
import { serverNow, setClockOffsetMs } from './clock'
import type { BBox, Envelope, Hello, Positions, RideView, Snapshot } from './contracts'
import { RIO_BBOX } from './geo'
import {
  applyEvent as reconcileEvent,
  applyPositions as reconcilePositions,
  applySnapshot as reconcileSnapshot,
  emptyPanelState,
  hydrateRide,
  type PanelState,
} from './reconcile'
import type { ConnectionStatus } from './ws-client'

export interface PanelStore extends PanelState {
  connection: {
    status: ConnectionStatus
    pod?: string
    clockOffsetMs: number
    lastEventAt?: number
  }
  viewport: BBox
  setStatus: (status: ConnectionStatus) => void
  onHello: (hello: Hello) => void
  setViewport: (bbox: BBox) => void
  applySnapshot: (snapshot: Snapshot, buffered: Envelope[]) => void
  applyEvent: (event: Envelope) => void
  applyPositions: (message: Positions) => void
  reset: () => void
}

/** Zustand store: actions only call the pure reconciliation functions. */
export const usePanelStore = create<PanelStore>((set, get) => ({
  ...emptyPanelState(),
  connection: { status: 'connecting', clockOffsetMs: 0 },
  viewport: RIO_BBOX,

  setStatus: (status) =>
    set((state) => ({ connection: { ...state.connection, status } })),

  onHello: (hello) => {
    const clockOffsetMs = hello.server_time_ms - Date.now()
    setClockOffsetMs(clockOffsetMs)
    set((state) => ({ connection: { ...state.connection, pod: hello.pod, clockOffsetMs } }))
  },

  setViewport: (viewport) => set({ viewport }),

  applySnapshot: (snapshot, buffered) =>
    set((state) => reconcileSnapshot(state, snapshot, buffered)),

  applyEvent: (event) => {
    const state = get()
    const unknownRide =
      !state.rides[event.ride_id] && !state.finished.some((ride) => ride.id === event.ride_id)
    set((current) => ({
      ...reconcileEvent(current, event),
      connection: { ...current.connection, lastEventAt: serverNow() },
    }))
    if (unknownRide) {
      // Pure reconciliation cannot do I/O: fetch the full ride outside of it.
      void getRide({ data: { id: event.ride_id } }).then((result) => {
        if (result.ok) set((current) => hydrateRide(current, result.data as RideView))
      })
    }
  },

  applyPositions: (message) => set((state) => reconcilePositions(state, message)),

  reset: () => set({ ...emptyPanelState(), connection: { status: 'connecting', clockOffsetMs: 0 } }),
}))