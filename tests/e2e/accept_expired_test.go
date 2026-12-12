//go:build e2e

package e2e

import (
	"testing"
	"time"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/events"
	"ridematching/tests/e2e/harness"
)

// TestAcceptAfterExpiry is Q01 §6.4: accepting an expired offer is rejected
// with 409 offer_not_current and the ride keeps matching.
func TestAcceptAfterExpiry(t *testing.T) {
	ctx := t.Context()

	passenger, err := harness.IdlePassenger(ctx, env.GW, env.API)
	if err != nil {
		t.Fatalf("choose a passenger: %v", err)
	}
	rideID, _ := requestRide(t, ctx, passenger.ID, passenger.Pos, destinationFor(t, passenger.Pos))

	offer := offerOf(t, waitEvent(t, rideID, events.TypeDriverOffered, env.Cfg.T(60*time.Second)))

	// Do not answer; the workflow expires the offer.
	expireTimeout := time.Until(offer.ExpiresAt) + 10*time.Second
	if expireTimeout < 10*time.Second {
		expireTimeout = 10 * time.Second
	}
	waitEventWhere(t, rideID, expireTimeout, func(e events.Envelope) bool {
		if e.Type != events.TypeOfferExpired {
			return false
		}
		var p events.OfferExpired
		return events.Decode(e, &p) == nil && p.OfferID == offer.OfferID
	})

	res, _, err := env.API.Accept(ctx, offer.OfferID, offer.DriverID)
	if err != nil {
		t.Fatalf("accept expired offer: %v", err)
	}
	if res.Status != 409 || res.Code != api.ErrOfferNotCurrent {
		t.Errorf("accept expired offer: %s, want 409 offer_not_current", res)
	}

	// The offer is EXPIRED and its driver is not on the ride.
	offers, err := env.PG.Offers(ctx, rideID)
	if err != nil {
		t.Fatalf("read offers: %v", err)
	}
	found := false
	for _, o := range offers {
		if o.ID == offer.OfferID {
			found = true
			if o.Status != "EXPIRED" {
				t.Errorf("offer %s status = %s, want EXPIRED", o.ID, o.Status)
			}
		}
	}
	if !found {
		t.Errorf("offer %s not found in Postgres", offer.OfferID)
	}
	driver, err := env.PG.Driver(ctx, offer.DriverID)
	if err != nil {
		t.Fatalf("read driver: %v", err)
	}
	if driver.Status == "ON_TRIP" && driver.OfferRide != nil && *driver.OfferRide == rideID {
		t.Errorf("driver %d is ON_TRIP for the ride after the offer expired", offer.DriverID)
	}

	// The ride continued: a new offer with a higher seq, or no driver at all.
	next := waitEventWhere(t, rideID, env.Cfg.T(60*time.Second), func(e events.Envelope) bool {
		switch e.Type {
		case events.TypeNoDriverFound:
			return true
		case events.TypeDriverOffered:
			var p events.DriverOffered
			return events.Decode(e, &p) == nil && p.Seq > offer.Seq
		default:
			return false
		}
	})
	t.Logf("ride continued with %s v%d", next.Type, next.Version)

	// Offer id format (C01).
	parsedRide, seq, err := events.ParseOfferID(offer.OfferID)
	if err != nil {
		t.Errorf("parse offer_id %q: %v", offer.OfferID, err)
	} else if parsedRide != rideID || seq != offer.Seq {
		t.Errorf("offer_id %q parsed as %s:%d, want %s:%d", offer.OfferID, parsedRide, seq, rideID, offer.Seq)
	}

	harness.CheckEventInvariants(t, env.GW, rideID)
	harness.CheckInvariants(t, ctx, env.PG)
}
