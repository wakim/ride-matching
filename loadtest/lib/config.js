// Common configuration for the k6 load tests (Q02).
//
// Every value can be overridden with `k6 run -e NAME=value ...` or through the
// environment of the k8s Job. Defaults follow tasks/Q02-load.md section 1;
// URLs, ids and the simulated clock follow docs/contracts/config.md.

const str = (v, d) => (v === undefined || v === '' ? d : v);
const num = (v, d) => (v === undefined || v === '' ? d : Number(v));

const PROFILE = str(__ENV.PROFILE, 'smoke');
if (['smoke', 'load', 'stress'].indexOf(PROFILE) < 0) {
  throw new Error('invalid PROFILE "' + PROFILE + '" (use smoke, load or stress)');
}

const RIDE_FLOW = str(__ENV.RIDE_FLOW, 'cancel');
if (['cancel', 'full'].indexOf(RIDE_FLOW) < 0) {
  throw new Error('invalid RIDE_FLOW "' + RIDE_FLOW + '" (use cancel or full)');
}

const TIME_WARP = num(__ENV.TIME_WARP, 1);
if (!(TIME_WARP >= 1)) {
  throw new Error('invalid TIME_WARP "' + __ENV.TIME_WARP + '" (integer >= 1)');
}

export const config = {
  INGEST_URL: str(__ENV.INGEST_URL, 'http://localhost:18081').replace(/\/+$/, ''),
  RIDEAPI_URL: str(__ENV.RIDEAPI_URL, 'http://localhost:18082').replace(/\/+$/, ''),
  PROFILE,
  BATCH: num(__ENV.BATCH, 500),
  ENTITY_BASE: num(__ENV.ENTITY_BASE, 100000),
  ENTITIES: num(__ENV.ENTITIES, 20000),
  SIM_DRIVERS: num(__ENV.SIM_DRIVERS, 500),
  SIM_PASSENGERS: num(__ENV.SIM_PASSENGERS, 200),
  RIDE_FLOW,
  TIME_WARP,
  SIM_EPOCH_MS: num(__ENV.SIM_EPOCH_MS, 1767225600000),
};

if (config.BATCH < 1) {
  throw new Error('BATCH must be >= 1');
}
// Default INGEST_MAX_BATCH is 5000 (docs/contracts/config.md).
if (config.BATCH > 5000) {
  throw new Error('BATCH must be <= INGEST_MAX_BATCH (default 5000)');
}
if (config.ENTITIES < 2) {
  throw new Error('ENTITIES must be >= 2');
}
if (config.ENTITY_BASE < 2001) {
  throw new Error('ENTITY_BASE must stay above the seed (2000 drivers / 1000 passengers)');
}
if (config.SIM_PASSENGERS < 1) {
  throw new Error('SIM_PASSENGERS must be >= 1');
}
