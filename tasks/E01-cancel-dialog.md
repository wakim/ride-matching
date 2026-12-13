---
id: E01
title: Cancel dialog and reject confirmation in the panel
track: extras
status: review
assignee: subagent-E01
depends_on: []
contracts: [http-api.md]
---

## Context

The Ride API already exposes `POST /v1/rides/{id}/cancel` with `{reason}` and `POST /v1/offers/{offer_id}/reject`, and the panel already calls both (`cancelRide`, `rejectOffer` in `web/panel/src/features/rides/server.ts`). The UX is poor: cancellation collects the reason with `window.prompt` and rejection has no confirmation.

## Objective

Give both destructive actions a proper flow: a cancel dialog with preset reasons plus free text, and a reject confirmation that shows the driver and the offer.

## Scope

In:
- Cancel dialog (presets + free text, reason required) used from the ride row.
- Reject confirmation dialog on the offer card.
- Keep the existing server functions and API payloads unchanged.

Out:
- New API fields or endpoints (the contracts already cover this).
- Changes to matching logic.

## Files

- `web/panel/src/features/rides/ride-row.tsx`
- `web/panel/src/features/rides/offer-card.tsx`
- `web/panel/src/features/rides/feedback.ts` (only if shared copy is needed)

## Specification

- Use the shadcn `Dialog` already in `web/panel/src/components/ui/` (do not add a dependency).
- Cancel presets, exactly these labels: `Passenger no-show`, `Wrong pickup point`, `Driver requested`, `Other`; with `Other` the free-text field is required. The final `reason` is the preset label or the free text.
- Disable the confirm button while the request is in flight; on error keep the dialog open and show the API error code.
- Reject: the confirmation shows `driver <id>` and the offer id; confirm calls the existing `rejectOffer`.
- No optimistic removal of the offer/ride: reconcile from the gateway/snapshot as today.
- Follow the existing panel style (Tailwind, shadcn); UI copy stays in English like the rest of the panel.

## Metrics and logs

No new metrics. Keep the existing `toast` feedback.

## Acceptance criteria

- [x] Cancel opens a dialog, requires a reason and sends it.
- [x] Reject asks for confirmation before calling the API.
- [x] No `window.prompt` remains for cancellation.
- [x] API errors stay visible in the dialog.
- [x] Lint and build pass in `web/panel`.

## How to test

`cd web/panel && pnpm lint && pnpm build`. With the cluster up, open the panel, request a ride, reject an offer from the offer card and cancel a ride from the row.

## Pitfalls

- `routeTree.gen.ts` is generated: never edit it by hand.
- Do not touch `web/panel/src/map/**` (there are local changes there).

## Implementer notes

- Cancel now opens a dialog from the ride row (no more `window.prompt`). The four presets are exactly the labels in the spec; choosing `Other` reveals a required free-text field. The confirm button stays disabled without a reason and while the request is in flight.
- On failure the dialog stays open and shows the API error code (plus its message); the existing toast feedback is kept. On success it closes and reconciles from the gateway/snapshot as before.
- Reject on the offer card now opens a confirmation showing `driver <id>` and the offer id; confirm calls the existing `rejectOffer`. Errors stay visible in the dialog and the offer is not removed optimistically.
- `feedback.ts` gained `failureText`, the shared inline error copy used by both dialogs.
- **Deviation:** `web/panel/src/components/ui/` has no shadcn `Dialog` (and `package.json` has no `@radix-ui/react-dialog`); adding it would break "do not add a dependency". I added `web/panel/src/features/rides/dialog.tsx`, a minimal wrapper over the native `<dialog>` (focus trap, Escape and backdrop from the platform). That file is outside the "Files" list.
- No changes to the server functions, API payloads or contracts.
- Checks: `pnpm typecheck`, `pnpm lint` and `pnpm build` pass in `web/panel`. The manual cluster test from "How to test" was not run (no cluster in this environment).
