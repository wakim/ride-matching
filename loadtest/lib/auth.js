// Dev JWT helper: POST /v1/dev/token plus a per-VU token cache.
//
// The cache is a plain object in the VU's own JS runtime, so each VU keeps its
// own tokens (k6 VUs do not share memory).
import http from 'k6/http';
import { fail } from 'k6';
import { config } from './config.js';

const cache = {};

export function token(role, id) {
  const key = id === undefined || id === null ? role : role + ':' + id;
  if (cache[key]) return cache[key];

  const payload = id === undefined || id === null ? { role: role } : { role: role, id: id };
  const res = http.post(config.RIDEAPI_URL + '/v1/dev/token', JSON.stringify(payload), {
    headers: { 'Content-Type': 'application/json' },
    tags: { name: 'dev_token' },
  });
  if (res.status === 404) {
    fail('POST /v1/dev/token -> 404: rideapi is running with DEV_MODE=false');
  }
  if (res.status !== 200) {
    fail('POST /v1/dev/token -> ' + res.status + ': ' + res.body);
  }
  const t = JSON.parse(res.body).token;
  cache[key] = t;
  return t;
}

export function authHeaders(t, extra) {
  const headers = { Authorization: 'Bearer ' + t };
  const e = extra || {};
  for (const k in e) {
    if (Object.prototype.hasOwnProperty.call(e, k)) headers[k] = e[k];
  }
  return headers;
}
