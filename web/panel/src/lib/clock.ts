/** Server clock offset learned from the gateway `hello` message. */
let clockOffsetMs = 0

/** Replaces the offset (`hello.server_time_ms - Date.now()`). */
export function setClockOffsetMs(offset: number): void {
  clockOffsetMs = offset
}

export function getClockOffsetMs(): number {
  return clockOffsetMs
}

/** Current time on the gateway/server clock, used by W02 for offer countdowns. */
export function serverNow(): number {
  return Date.now() + clockOffsetMs
}