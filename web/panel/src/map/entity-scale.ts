import { create } from 'zustand'

const STORAGE_KEY = 'rm:panel:entity-scale'

export const ENTITY_SCALE_MIN = 0.5
export const ENTITY_SCALE_MAX = 3
export const ENTITY_SCALE_STEP = 0.1
export const ENTITY_SCALE_DEFAULT = 1

/** Clamps a slider value to the supported range, rounded to the step. */
export function clampEntityScale(value: number): number {
  if (!Number.isFinite(value)) return ENTITY_SCALE_DEFAULT
  const stepped = Math.round(value / ENTITY_SCALE_STEP) * ENTITY_SCALE_STEP
  return Math.min(ENTITY_SCALE_MAX, Math.max(ENTITY_SCALE_MIN, Number(stepped.toFixed(1))))
}

function readStoredScale(): number {
  try {
    if (typeof localStorage === 'undefined') return ENTITY_SCALE_DEFAULT
    const raw = localStorage.getItem(STORAGE_KEY)
    if (raw === null) return ENTITY_SCALE_DEFAULT
    return clampEntityScale(Number(raw))
  } catch {
    return ENTITY_SCALE_DEFAULT
  }
}

interface EntityScaleState {
  /** Multiplier applied to the car and passenger markers on the map. */
  scale: number
  setScale: (scale: number) => void
}

export const useEntityScale = create<EntityScaleState>((set) => ({
  scale: ENTITY_SCALE_DEFAULT,
  setScale: (scale) => {
    const next = clampEntityScale(scale)
    try {
      localStorage.setItem(STORAGE_KEY, String(next))
    } catch {
      // Storage disabled: keep the value in memory only.
    }
    set({ scale: next })
  },
}))

/** Restores the persisted scale after hydration (the SSR markup uses the default). */
export function hydrateEntityScale(): void {
  useEntityScale.setState({ scale: readStoredScale() })
}
