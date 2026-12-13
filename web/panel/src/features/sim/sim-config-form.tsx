import { useEffect, useState, type ReactNode } from 'react'
import { Pause, Play, Save, TimerReset, Zap } from 'lucide-react'
import { toast } from 'sonner'
import { Badge } from '~/components/ui/badge'
import { Button } from '~/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '~/components/ui/card'
import type { SimConfig } from '~/lib/contracts'
import { getSimConfig, putSimConfig } from './server'

const FULL_FLEET_KEY = 'rm:sim:full-fleet-drivers'
const SPEED = { min: 5, max: 120 }
const JITTER = { min: 0, max: 0.5, step: 0.05 }
const NOISE = { min: 0, max: 50 }
const WARP = { min: 1, max: 60 }
const WARP_PRESETS = [1, 2, 5, 10] as const

/** Client-side limits from the task (the simulator still owns the final word, e.g. SIM_DRIVERS). */
function validate(config: SimConfig): string[] {
  const errors: string[] = []
  if (config.speed_kmh < SPEED.min || config.speed_kmh > SPEED.max) {
    errors.push('speed_kmh must be between 5 and 120')
  }
  if (config.speed_jitter < JITTER.min || config.speed_jitter > JITTER.max) {
    errors.push('speed_jitter must be between 0 and 0,5')
  }
  if (config.gps_noise_m < NOISE.min || config.gps_noise_m > NOISE.max) {
    errors.push('gps_noise_m must be between 0 and 50')
  }
  if (!Number.isInteger(config.active_drivers) || config.active_drivers < 0) {
    errors.push('active_drivers must be an integer ≥ 0')
  }
  if (!Number.isInteger(config.active_passengers) || config.active_passengers < 0) {
    errors.push('active_passengers must be an integer ≥ 0')
  }
  if (!Number.isInteger(config.time_warp) || config.time_warp < WARP.min || config.time_warp > WARP.max) {
    errors.push('time_warp must be an integer between 1 and 60')
  }
  return errors
}

/** Only the fields that differ from the last SimConfig received from the simulator. */
function diff(base: SimConfig, next: SimConfig): Partial<SimConfig> {
  const patch: Partial<SimConfig> = {}
  if (base.paused !== next.paused) patch.paused = next.paused
  if (base.speed_kmh !== next.speed_kmh) patch.speed_kmh = next.speed_kmh
  if (base.speed_mode !== next.speed_mode) patch.speed_mode = next.speed_mode
  if (base.speed_jitter !== next.speed_jitter) patch.speed_jitter = next.speed_jitter
  if (base.stops !== next.stops) patch.stops = next.stops
  if (base.gps_noise_m !== next.gps_noise_m) patch.gps_noise_m = next.gps_noise_m
  if (base.active_drivers !== next.active_drivers) patch.active_drivers = next.active_drivers
  if (base.active_passengers !== next.active_passengers) {
    patch.active_passengers = next.active_passengers
  }
  if (base.time_warp !== next.time_warp) patch.time_warp = next.time_warp
  return patch
}

function Field({ label, hint, children }: { label: string; hint?: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-1 text-xs">
      <span className="flex items-baseline justify-between gap-2">
        <span className="font-medium">{label}</span>
        {hint && <span className="text-[10px] text-muted-foreground">{hint}</span>}
      </span>
      {children}
    </div>
  )
}

function Toggle({
  checked,
  onChange,
  label,
}: {
  checked: boolean
  onChange: (value: boolean) => void
  label: string
}) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={label}
      onClick={() => onChange(!checked)}
      className={
        'relative inline-flex h-5 w-9 shrink-0 items-center rounded-full border transition-colors ' +
        (checked ? 'bg-primary' : 'bg-muted')
      }
    >
      <span
        aria-hidden
        className={
          'block size-4 rounded-full bg-card shadow transition-transform ' +
          (checked ? 'translate-x-4' : 'translate-x-0.5')
        }
      />
    </button>
  )
}

function Range({
  value,
  min,
  max,
  step,
  onChange,
  format,
}: {
  value: number
  min: number
  max: number
  step: number
  onChange: (value: number) => void
  format: (value: number) => string
}) {
  return (
    <div className="flex items-center gap-2">
      <input
        type="range"
        min={min}
        max={max}
        step={step}
        value={value}
        onChange={(event) => onChange(Number(event.target.value))}
        className="h-1.5 flex-1 cursor-pointer appearance-none rounded-full bg-muted accent-primary"
      />
      <span className="w-12 text-right text-[11px] text-muted-foreground tabular-nums">
        {format(value)}
      </span>
    </div>
  )
}

function NumberInput({
  value,
  min,
  max,
  step = 1,
  onChange,
  className = '',
}: {
  value: number
  min?: number
  max?: number
  step?: number
  onChange: (value: number) => void
  className?: string
}) {
  return (
    <input
      type="number"
      value={value}
      min={min}
      max={max}
      step={step}
      onChange={(event) => {
        const next = event.target.valueAsNumber
        onChange(Number.isFinite(next) ? next : 0)
      }}
      className={
        'h-8 w-full rounded-md border bg-background px-2 text-right text-xs tabular-nums ' + className
      }
    />
  )
}

/** Simulator tab: live SimConfig form with validation, shortcuts and partial submission. */
export function SimConfigForm() {
  const [config, setConfig] = useState<SimConfig | null>(null)
  const [form, setForm] = useState<SimConfig | null>(null)
  const [loading, setLoading] = useState(true)
  const [applying, setApplying] = useState(false)

  useEffect(() => {
    let cancelled = false
    void getSimConfig().then((result) => {
      if (cancelled) return
      setLoading(false)
      if (result.ok) {
        setConfig(result.data)
        setForm(result.data)
      } else {
        toast.error('SimConfig: ' + result.message)
      }
    })
    return () => {
      cancelled = true
    }
  }, [])

  function update(patch: Partial<SimConfig>): void {
    setForm((current) => (current ? { ...current, ...patch } : current))
  }

  async function apply(patch?: Partial<SimConfig>): Promise<void> {
    if (!form || applying) return
    const payload = patch ?? diff(config ?? form, form)
    if (Object.keys(payload).length === 0) {
      toast.info('Nothing changed')
      return
    }
    if (!patch) {
      const errors = validate(form)
      if (errors.length > 0) {
        toast.error(errors[0])
        return
      }
    }
    setApplying(true)
    try {
      const result = await putSimConfig({ data: payload })
      if (result.ok) {
        setConfig(result.data)
        setForm(result.data)
        toast.success('Applied; all pods in ≤ 1 s')
      } else {
        toast.error(result.message)
      }
    } catch {
      toast.error('SimConfig request failed')
    } finally {
      setApplying(false)
    }
  }

  function fewCars(): void {
    if (!form) return
    if (form.active_drivers !== 20) {
      try {
        localStorage.setItem(FULL_FLEET_KEY, String(form.active_drivers))
      } catch {
        // Storage disabled: "Full fleet" just will not have a value to restore.
      }
    }
    void apply({ active_drivers: 20 })
  }

  function fullFleet(): void {
    let saved: number | null = null
    try {
      const raw = localStorage.getItem(FULL_FLEET_KEY)
      if (raw !== null) saved = Number(raw)
    } catch {
      // Storage disabled: nothing to restore.
    }
    if (saved === null || !Number.isFinite(saved) || saved < 0) {
      toast.info('No previous fleet size stored yet')
      return
    }
    void apply({ active_drivers: saved })
  }

  if (loading || !form) {
    return (
      <Card className="gap-3 py-4">
        <CardHeader className="px-4">
          <CardTitle className="flex items-center gap-2 text-sm">
            <Zap className="size-4" /> Simulator
          </CardTitle>
          <CardDescription className="text-[11px]">
            {loading ? 'Loading SimConfig…' : 'SimConfig unavailable (is the simulator up?)'}
          </CardDescription>
        </CardHeader>
      </Card>
    )
  }

  return (
    <div className="flex flex-col gap-3">
      <Card className="gap-3 py-4">
        <CardHeader className="px-4">
          <div className="flex items-center justify-between gap-2">
            <CardTitle className="flex items-center gap-2 text-sm">
              <Zap className="size-4" /> Simulator
            </CardTitle>
            <Badge variant={form.paused ? 'destructive' : 'secondary'}>
              {form.paused ? 'paused' : 'running'}
            </Badge>
          </div>
          <CardDescription className="text-[11px]">
            Live SimConfig. Apply sends only the fields that changed.
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-3 px-4">
          <div className="flex flex-wrap items-center gap-2">
            <Button
              size="sm"
              variant={form.paused ? 'default' : 'outline'}
              disabled={applying}
              onClick={() => void apply({ paused: !form.paused })}
            >
              {form.paused ? <Play /> : <Pause />}
              {form.paused ? 'Resume' : 'Pause'}
            </Button>
            <Button size="sm" variant="outline" disabled={applying} onClick={fewCars}>
              Few cars (20)
            </Button>
            <Button size="sm" variant="outline" disabled={applying} onClick={fullFleet}>
              Full fleet
            </Button>
            <Button size="sm" className="ml-auto" disabled={applying} onClick={() => void apply()}>
              <Save /> {applying ? 'Applying…' : 'Apply'}
            </Button>
          </div>

          <div className="grid grid-cols-2 gap-3">
            <Field label="paused" hint="all pods">
              <Toggle checked={form.paused} onChange={(value) => update({ paused: value })} label="paused" />
            </Field>
            <Field label="stops" hint="stop at lights">
              <Toggle checked={form.stops} onChange={(value) => update({ stops: value })} label="stops" />
            </Field>

            <div className="col-span-2">
              <Field label="speed_kmh" hint={SPEED.min + '–' + SPEED.max}>
                <Range
                  value={form.speed_kmh}
                  min={SPEED.min}
                  max={SPEED.max}
                  step={1}
                  onChange={(value) => update({ speed_kmh: value })}
                  format={(value) => String(Math.round(value))}
                />
              </Field>
            </div>

            <Field label="speed_mode">
              <select
                value={form.speed_mode}
                onChange={(event) =>
                  update({ speed_mode: event.target.value === 'osrm' ? 'osrm' : 'fixed' })
                }
                className="h-8 w-full rounded-md border bg-background px-2 text-xs"
              >
                <option value="fixed">fixed</option>
                <option value="osrm">osrm</option>
              </select>
            </Field>
            <Field label="gps_noise_m" hint={NOISE.min + '–' + NOISE.max}>
              <NumberInput
                value={form.gps_noise_m}
                min={NOISE.min}
                max={NOISE.max}
                onChange={(value) => update({ gps_noise_m: value })}
              />
            </Field>

            <div className="col-span-2">
              <Field label="speed_jitter" hint={JITTER.min + '–' + JITTER.max}>
                <Range
                  value={form.speed_jitter}
                  min={JITTER.min}
                  max={JITTER.max}
                  step={JITTER.step}
                  onChange={(value) => update({ speed_jitter: value })}
                  format={(value) => value.toFixed(2).replace('.', ',')}
                />
              </Field>
            </div>

            <div className="col-span-2">
              <Field label="time_warp" hint={WARP.min + '–' + WARP.max + '×'}>
                <div className="flex flex-col gap-2">
                  <div className="flex flex-wrap items-center gap-1.5">
                    {WARP_PRESETS.map((preset) => (
                      <Button
                        key={preset}
                        size="sm"
                        variant={form.time_warp === preset ? 'default' : 'outline'}
                        disabled={applying}
                        onClick={() => void apply({ time_warp: preset })}
                      >
                        {preset}×
                      </Button>
                    ))}
                    <span className="ml-auto text-[10px] text-muted-foreground">
                      presets apply instantly
                    </span>
                  </div>
                  <Range
                    value={form.time_warp}
                    min={WARP.min}
                    max={WARP.max}
                    step={1}
                    onChange={(value) => update({ time_warp: value })}
                    format={(value) => `${value}×`}
                  />
                </div>
              </Field>
            </div>

            <Field label="active_drivers" hint="max SIM_DRIVERS, checked by the API">
              <NumberInput
                value={form.active_drivers}
                min={0}
                onChange={(value) => update({ active_drivers: value })}
              />
            </Field>
            <Field label="active_passengers" hint="max SIM_PASSENGERS, checked by the API">
              <NumberInput
                value={form.active_passengers}
                min={0}
                onChange={(value) => update({ active_passengers: value })}
              />
            </Field>
          </div>
        </CardContent>
      </Card>

      <div className="flex items-start gap-2 rounded-md border border-dashed px-3 py-2 text-[11px] text-muted-foreground">
        <TimerReset className="mt-0.5 size-3.5 shrink-0" />
        <span>
          <span className="font-medium text-foreground">TIME_WARP</span> in the deploy (Tilt/Helm) is
          the boot default; the runtime value is controlled here through sim:config and applies to
          every pod within ≤ 1 s.
        </span>
      </div>
    </div>
  )
}