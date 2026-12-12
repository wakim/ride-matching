import { useSyncExternalStore } from 'react'

export type Theme = 'light' | 'dark' | 'system'
export type ResolvedTheme = 'light' | 'dark'

export const THEME_STORAGE_KEY = 'rm-panel-theme'

/**
 * Inline script rendered in the document head: applies the saved theme before
 * the first paint so the page never flashes the wrong theme on load.
 */
export const themeInitScript =
  "(function(){try{var t=localStorage.getItem('" +
  THEME_STORAGE_KEY +
  "');if(t!=='light'&&t!=='dark')t='system';var d=t==='dark'||(t==='system'&&window.matchMedia('(prefers-color-scheme: dark)').matches);document.documentElement.classList.toggle('dark',d)}catch(e){}})()"

let current: Theme | null = null
let mediaQuery: MediaQueryList | null = null
const listeners = new Set<() => void>()

function isTheme(value: string | null): value is Theme {
  return value === 'light' || value === 'dark' || value === 'system'
}

/** Saved preference, or 'system' when nothing valid is stored. */
export function getStoredTheme(): Theme {
  if (typeof localStorage === 'undefined') return 'system'
  try {
    const stored = localStorage.getItem(THEME_STORAGE_KEY)
    return isTheme(stored) ? stored : 'system'
  } catch {
    return 'system'
  }
}

/** Theme currently indicated by the OS/browser. */
export function systemTheme(): ResolvedTheme {
  if (typeof window === 'undefined') return 'light'
  return window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
}

/** 'system' resolved against the OS preference. */
export function resolveTheme(theme: Theme): ResolvedTheme {
  return theme === 'system' ? systemTheme() : theme
}

/** Applies the theme to <html> (the '.dark' class drives the Tailwind dark variant). */
export function applyTheme(theme: Theme): void {
  if (typeof document === 'undefined') return
  document.documentElement.classList.toggle('dark', resolveTheme(theme) === 'dark')
}

/** Persists and applies a new preference. */
export function setTheme(theme: Theme): void {
  current = theme
  try {
    localStorage.setItem(THEME_STORAGE_KEY, theme)
  } catch {
    // Storage can be unavailable (private mode); the in-memory value still works.
  }
  applyTheme(theme)
  for (const listener of listeners) listener()
}

function onSystemThemeChange(): void {
  if (current !== 'system') return
  applyTheme('system')
  for (const listener of listeners) listener()
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener)
  if (listeners.size === 1 && typeof window !== 'undefined') {
    mediaQuery = window.matchMedia('(prefers-color-scheme: dark)')
    mediaQuery.addEventListener('change', onSystemThemeChange)
  }
  return () => {
    listeners.delete(listener)
    if (listeners.size === 0 && mediaQuery) {
      mediaQuery.removeEventListener('change', onSystemThemeChange)
      mediaQuery = null
    }
  }
}

function getSnapshot(): Theme {
  if (current === null) current = getStoredTheme()
  return current
}

function getServerSnapshot(): Theme {
  return 'system'
}

function getResolvedSnapshot(): ResolvedTheme {
  return resolveTheme(getSnapshot())
}

function getServerResolvedSnapshot(): ResolvedTheme {
  return 'light'
}

/** Current preference ('light' | 'dark' | 'system'); hydration-safe. */
export function useTheme(): Theme {
  return useSyncExternalStore(subscribe, getSnapshot, getServerSnapshot)
}

/** Theme actually applied to the page; hydration-safe. */
export function useResolvedTheme(): ResolvedTheme {
  return useSyncExternalStore(subscribe, getResolvedSnapshot, getServerResolvedSnapshot)
}
