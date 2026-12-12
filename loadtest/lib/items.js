// LocationItem generation for the synthetic entities used by ingest.js.
//
// See docs/contracts/events.md (LocationItem) and tasks/Q02-load.md section 2.
// Ids are >= ENTITY_BASE (default 100000), far above the seed (2000 drivers /
// 1000 passengers), so FindCandidates discards them in Postgres and the
// simulator is not affected. There is no ride_id/phase: the Processor's ride
// path is never triggered.
import { config } from './config.js';
import { moveByMeters, randomPointNearHotspot } from './geo.js';

export class ItemGenerator {
  constructor(vu, vuCount) {
    const slots = Math.max(1, Math.floor(config.ENTITIES / vuCount));
    this.start = ((vu - 1) % vuCount) * slots;
    this.count = slots;
    this.cursor = 0;
    this.seq = {};
    this.pos = {};
  }

  // Even slots are drivers, odd slots are passengers; both kinds share the
  // numeric range starting at ENTITY_BASE.
  entity(slot) {
    const idx = this.start + slot;
    const kind = idx % 2 === 0 ? 'driver' : 'passenger';
    return { kind: kind, id: kind + ':' + (config.ENTITY_BASE + idx) };
  }

  next(n) {
    const items = [];
    const now = Date.now();
    for (let i = 0; i < n; i++) {
      const slot = this.cursor % this.count;
      this.cursor++;
      const e = this.entity(slot);

      // Strictly increasing per entity: the millisecond component dominates
      // the local counter (same formula for every VU, disjoint ranges).
      const s = (this.seq[e.id] || 0) + 1;
      this.seq[e.id] = s;

      let p = this.pos[e.id];
      if (!p) {
        p = randomPointNearHotspot();
      } else {
        p = moveByMeters(p, 5 + Math.random() * 15, Math.random() * 360);
      }
      this.pos[e.id] = p;

      items.push({
        entity_id: e.id,
        kind: e.kind,
        seq: now * 1000 + s,
        lat: p.lat,
        lng: p.lng,
        speed_kmh: Math.round(Math.random() * 600) / 10,
        heading: Math.round(Math.random() * 3600) / 10,
        sim_ts_ms: config.SIM_EPOCH_MS + (now - config.SIM_EPOCH_MS) * config.TIME_WARP,
        sent_at_ms: now,
      });
    }
    return items;
  }
}
