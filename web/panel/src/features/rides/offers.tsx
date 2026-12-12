import { useMemo } from 'react'
import { usePanelStore } from '~/lib/store'
import { OfferCard } from './offer-card'

export { OfferCard } from './offer-card'

/** Offers tab: open offers sorted by expiry, with an inline count. */
export function OffersTab() {
  const offers = usePanelStore((state) => state.offers)
  const sorted = useMemo(
    () =>
      Object.values(offers).sort(
        (a, b) => Date.parse(a.expires_at) - Date.parse(b.expires_at),
      ),
    [offers],
  )

  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-baseline justify-between">
        <h2 className="text-sm font-semibold">Offers ({sorted.length})</h2>
        <span className="text-[11px] text-muted-foreground">answer before expiry</span>
      </div>
      {sorted.length === 0 ? (
        <p className="rounded-md border border-dashed px-3 py-6 text-center text-xs text-muted-foreground">
          No open offers. Request a ride and wait for a driver.
        </p>
      ) : (
        sorted.map((offer) => <OfferCard key={offer.id} offer={offer} />)
      )}
    </div>
  )
}