import { useEffect, useRef, useState } from 'react'
import { serverNow } from '~/lib/clock'

/** Offer countdown on the server clock, never the browser clock. */
export function remainingMs(expiresAt: string, nowMs: number = serverNow()): number {
  const expires = Date.parse(expiresAt)
  return Number.isFinite(expires) ? expires - nowMs : 0
}

/** `7,3 s` (one decimal, pt-BR separator). */
export function formatRemaining(ms: number): string {
  return `${(Math.max(0, ms) / 1000).toFixed(1).replace('.', ',')} s`
}

/** Clamped fraction of the largest remaining time seen on this card. */
export function progressRatio(remaining: number, maxRemaining: number): number {
  if (maxRemaining <= 0) return 0
  return Math.min(1, Math.max(0, remaining / maxRemaining))
}

/** 100 ms tick, corrected by the gateway `hello` clock offset (W01). */
export function useCountdown(expiresAt: string) {
  const [nowMs, setNowMs] = useState(() => serverNow())
  const maxRemaining = useRef(0)

  useEffect(() => {
    const timer = setInterval(() => setNowMs(serverNow()), 100)
    return () => clearInterval(timer)
  }, [])

  const remaining = remainingMs(expiresAt, nowMs)
  if (remaining > maxRemaining.current) maxRemaining.current = remaining

  return {
    remainingMs: remaining,
    label: formatRemaining(remaining),
    progress: progressRatio(remaining, maxRemaining.current),
    expiring: remaining <= 0,
  }
}