// Ride request + offer acceptance load test.
//
//   k6 run -e PROFILE=smoke loadtest/rides.js
//   k6 run -e PROFILE=load  loadtest/rides.js
//   k6 run -e RIDE_FLOW=full -e PROFILE=smoke loadtest/rides.js
//
// Two scenarios run together:
//   requesters - POST /v1/rides with the ops token (see lib/auth.js);
//   acceptor   - 1 VU that reads GET /v1/rides?status=active, accepts the
//                pending offers with the offer's driver token and drives the
//                ride (cancel after ASSIGNED, or start when RIDE_FLOW=full).
//
// See tasks/Q02-load.md section 3 and docs/contracts/http-api.md. The VUs do
// not share memory: the requester never passes the ride_id along, the acceptor
// discovers rides from the snapshot and measures from RideView.created_at.
//
// ATTENTION: teardown() cancels EVERY ride still active in the environment.
// That is acceptable only in a test-only cluster (the task allows it); there
// is no way to share per-VU ride ids back to teardown().
import http from 'k6/http';
import { check, sleep, fail } from 'k6';
import { Counter, Trend } from 'k6/metrics';
import { randomBytes } from 'k6/crypto';
import { config } from './lib/config.js';
import { randomPointNearHotspot, destinationFrom } from './lib/geo.js';
import { token, authHeaders } from './lib/auth.js';

const PROFILES = {
  // The arrival-rate executors only accept integer rates: smoke uses
  // timeUnit 10s (2 per 10s = 0.2 requests/s) to express the fractional rate.
  smoke: {
    timeUnit: '10s',
    startRate: 2,
    stages: [{ target: 2, duration: '2m' }],
    duration: '2m',
    preAllocatedVUs: 5,
    maxVUs: 10,
  },
  load: {
    timeUnit: '1s',
    startRate: 1,
    stages: [{ target: 3, duration: '10m' }],
    duration: '10m',
    preAllocatedVUs: 30,
    maxVUs: 60,
  },
  stress: {
    timeUnit: '1s',
    startRate: 1,
    stages: [{ target: 10, duration: '10m' }],
    duration: '10m',
    preAllocatedVUs: 100,
    maxVUs: 200,
  },
};

const profile = PROFILES[config.PROFILE];

export const options = {
  scenarios: {
    requesters: {
      executor: 'ramping-arrival-rate',
      startRate: profile.startRate,
      timeUnit: profile.timeUnit,
      stages: profile.stages,
      preAllocatedVUs: profile.preAllocatedVUs,
      maxVUs: profile.maxVUs,
      exec: 'requester',
    },
    acceptor: {
      executor: 'constant-vus',
      vus: 1,
      duration: profile.duration,
      exec: 'acceptor',
    },
  },
  thresholds:
    config.PROFILE === 'load'
      ? {
          'http_req_duration{name:create_ride}': ['p(95)<500'],
          'http_req_duration{name:accept}': ['p(95)<1500'],
          'http_req_failed{name:create_ride}': ['rate<0.01'],
          'time_to_assigned': ['p(95)<' + 5000 / config.TIME_WARP],
          checks: ['rate>0.98'],
        }
      : {},
  summaryTrendStats: ['avg', 'min', 'max', 'p(95)', 'p(99)'],
};

const timeToOffer = new Trend('time_to_offer');
const timeToAssigned = new Trend('time_to_assigned');
const ridesNoDriver = new Counter('rides_no_driver');
const acceptConflicts = new Counter('accept_conflicts');
const dependencyUnavailable = new Counter('dependency_unavailable');

// Per-VU state (each VU runs its own copy of the module).
let state = null;

function initState() {
  state = {
    answered: {}, // offer id -> answered with 200/409
    cancelled: {}, // ride id -> cancel already sent
    started: {}, // ride id -> start already sent
    rides: {}, // ride id -> { createdAt, assigned, offered }
    active: {}, // ride ids present in the previous snapshot
  };
}

function uuidv4() {
  const bytes = new Uint8Array(randomBytes(16));
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  let hex = '';
  for (let i = 0; i < bytes.length; i++) {
    hex += (bytes[i] + 0x100).toString(16).slice(1);
  }
  return (
    hex.slice(0, 8) +
    '-' +
    hex.slice(8, 12) +
    '-' +
    hex.slice(12, 16) +
    '-' +
    hex.slice(16, 20) +
    '-' +
    hex.slice(20)
  );
}

// Go time.Time marshals RFC3339 with nanoseconds; parse any fraction length.
function parseRfc3339(s) {
  if (!s) return NaN;
  const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})$/.exec(s);
  if (!m) return Date.parse(s);
  const frac = m[7] ? (m[7] + '000').slice(0, 3) : '000';
  let t = Date.UTC(+m[1], +m[2] - 1, +m[3], +m[4], +m[5], +m[6], +frac);
  if (m[8] !== 'Z') {
    const sign = m[8].charAt(0) === '-' ? -1 : 1;
    const minutes = +m[8].slice(1, 3) * 60 + +m[8].slice(4, 6);
    t -= sign * minutes * 60000;
  }
  return t;
}

function errorCode(res) {
  if (res.status !== 409) return null;
  try {
    return res.json('error');
  } catch (e) {
    return null;
  }
}

function acceptConflict(res) {
  const code = errorCode(res);
  return code === 'offer_not_current' || code === 'offer_lost' ? code : null;
}

function isError(res, code) {
  return errorCode(res) === code;
}

function noteDependency(res, route) {
  if (res.status === 503) dependencyUnavailable.add(1, { route: route });
}

export function requester() {
  const ops = token('ops');
  const passengerId = 1 + Math.floor(Math.random() * config.SIM_PASSENGERS);
  const pickup = randomPointNearHotspot();
  const dest = destinationFrom(pickup, 1000, 4000);

  const res = http.post(
    config.RIDEAPI_URL + '/v1/rides',
    JSON.stringify({ passenger_id: passengerId, pickup: pickup, dest: dest }),
    {
      headers: authHeaders(ops, {
        'Content-Type': 'application/json',
        'Idempotency-Key': uuidv4(),
      }),
      tags: { name: 'create_ride' },
    }
  );
  noteDependency(res, 'create_ride');
  check(res, { 'create_ride: status 201': (r) => r.status === 201 });
}

export function acceptor() {
  if (state === null) initState();

  const ops = token('ops');
  const res = http.get(config.RIDEAPI_URL + '/v1/rides?status=active', {
    headers: authHeaders(ops),
    tags: { name: 'snapshot' },
  });
  noteDependency(res, 'snapshot');
  if (!check(res, { 'snapshot: status 200': (r) => r.status === 200 })) {
    sleep(0.25);
    return;
  }

  const snap = res.json();
  const now = Date.now();
  const current = {};

  for (let i = 0; i < snap.rides.length; i++) {
    const ride = snap.rides[i];
    current[ride.id] = true;
    let st = state.rides[ride.id];
    if (!st) {
      st = state.rides[ride.id] = {
        createdAt: parseRfc3339(ride.created_at),
        assigned: false,
        offered: false,
      };
    }
    if (ride.status === 'ASSIGNED' && !st.assigned) {
      st.assigned = true;
      if (isFinite(st.createdAt)) timeToAssigned.add(now - st.createdAt);
    }
  }

  // First offer of a ride: it stays REQUESTED until then (CHANGES.md C10).
  for (let i = 0; i < snap.offers.length; i++) {
    const offer = snap.offers[i];
    const st = state.rides[offer.ride_id];
    if (st && !st.offered) {
      st.offered = true;
      if (isFinite(st.createdAt)) timeToOffer.add(now - st.createdAt);
    }
  }

  // Terminal states leave the active snapshot. A ride that disappeared
  // without ever being ASSIGNED is a NO_DRIVER candidate; confirm with
  // GET /v1/rides/{id}.
  for (const id in state.active) {
    if (current[id]) continue;
    const st = state.rides[id];
    delete state.active[id];
    if (st && st.assigned) continue;
    const one = http.get(config.RIDEAPI_URL + '/v1/rides/' + id, {
      headers: authHeaders(ops),
      tags: { name: 'ride_status' },
    });
    noteDependency(one, 'ride_status');
    if (one.status === 200) {
      let status = null;
      try {
        status = one.json('status');
      } catch (e) {
        status = null;
      }
      if (status === 'NO_DRIVER') ridesNoDriver.add(1);
    }
  }
  state.active = current;

  for (let i = 0; i < snap.offers.length; i++) {
    const offer = snap.offers[i];
    if (state.answered[offer.id]) continue;
    const driverToken = token('driver', offer.driver_id);
    const acc = http.post(
      config.RIDEAPI_URL + '/v1/offers/' + encodeURIComponent(offer.id) + '/accept',
      null,
      { headers: authHeaders(driverToken), tags: { name: 'accept' } }
    );
    noteDependency(acc, 'accept');
    const conflict = acceptConflict(acc);
    if (conflict) acceptConflicts.add(1, { code: conflict });
    check(acc, { 'accept: 200 or offer conflict': (r) => r.status === 200 || conflict !== null });
    if (acc.status === 200 || conflict !== null) state.answered[offer.id] = true;
  }

  for (let i = 0; i < snap.rides.length; i++) {
    const ride = snap.rides[i];
    if (config.RIDE_FLOW === 'cancel' && ride.status === 'ASSIGNED' && !state.cancelled[ride.id]) {
      state.cancelled[ride.id] = true;
      const c = http.post(
        config.RIDEAPI_URL + '/v1/rides/' + ride.id + '/cancel',
        JSON.stringify({ reason: 'k6' }),
        {
          headers: authHeaders(ops, { 'Content-Type': 'application/json' }),
          tags: { name: 'cancel' },
        }
      );
      noteDependency(c, 'cancel');
      check(c, { 'cancel: 200 or invalid_state': (r) => r.status === 200 || isError(r, 'invalid_state') });
    } else if (config.RIDE_FLOW === 'full' && ride.status === 'ARRIVED' && !state.started[ride.id]) {
      state.started[ride.id] = true;
      const s = http.post(config.RIDEAPI_URL + '/v1/rides/' + ride.id + '/start', null, {
        headers: authHeaders(ops),
        tags: { name: 'start' },
      });
      noteDependency(s, 'start');
      check(s, { 'start: 200 or invalid_state': (r) => r.status === 200 || isError(r, 'invalid_state') });
    }
  }

  sleep(0.25);
}

export function setup() {
  const ops = token('ops');
  const res = http.get(config.RIDEAPI_URL + '/v1/rides?status=active', {
    headers: authHeaders(ops),
    tags: { name: 'setup_snapshot' },
  });
  if (res.status === 401 || res.status === 403) {
    fail('GET /v1/rides?status=active -> ' + res.status + ': check the ops token / DEV_MODE');
  }
  if (res.status !== 200) {
    fail('GET /v1/rides?status=active -> ' + res.status + ': ' + res.body);
  }
  return { ops: ops };
}

export function teardown(data) {
  if (!data || !data.ops) return;
  const res = http.get(config.RIDEAPI_URL + '/v1/rides?status=active', {
    headers: authHeaders(data.ops),
    tags: { name: 'teardown_snapshot' },
  });
  if (res.status !== 200) return;
  let rides = [];
  try {
    rides = res.json('rides') || [];
  } catch (e) {
    return;
  }
  for (let i = 0; i < rides.length; i++) {
    http.post(
      config.RIDEAPI_URL + '/v1/rides/' + rides[i].id + '/cancel',
      JSON.stringify({ reason: 'k6 teardown' }),
      {
        headers: authHeaders(data.ops, { 'Content-Type': 'application/json' }),
        tags: { name: 'teardown_cancel' },
      }
    );
  }
}

function summaryLine(name, metric) {
  if (!metric || !metric.values) return '';
  const v = metric.values;
  const parts = [];
  ['count', 'rate', 'avg', 'p(95)', 'p(99)', 'max'].forEach((k) => {
    if (v[k] !== undefined) parts.push(k + '=' + Math.round(v[k] * 1000) / 1000);
  });
  return '  ' + name + ' '.repeat(Math.max(1, 26 - name.length)) + parts.join(' ');
}

function textSummary(data) {
  const m = data.metrics || {};
  const lines = ['', 'rides [' + config.PROFILE + ' / ' + config.RIDE_FLOW + ']', ''];
  [
    'http_req_duration',
    'http_req_failed',
    'checks',
    'time_to_offer',
    'time_to_assigned',
    'rides_no_driver',
    'accept_conflicts',
    'dependency_unavailable',
  ].forEach((name) => {
    const line = summaryLine(name, m[name]);
    if (line) lines.push(line);
  });
  lines.push('');
  return lines.join('\n');
}

export function handleSummary(data) {
  const result = {};
  result['loadtest/out/rides-' + config.PROFILE + '.json'] = JSON.stringify(data, null, 2);
  result.stdout = textSummary(data);
  return result;
}
