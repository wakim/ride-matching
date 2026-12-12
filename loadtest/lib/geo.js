// Rio de Janeiro geometry helpers (docs/contracts/config.md, "Map region").

export const RIO_BBOX = {
  minLng: -43.8,
  minLat: -23.08,
  maxLng: -43.09,
  maxLat: -22.74,
};

// Hotspots and their relative weights (contract).
const HOTSPOTS = [
  { lat: -22.9035, lng: -43.178, weight: 5 }, // Centro
  { lat: -22.9711, lng: -43.1822, weight: 4 }, // Copacabana
  { lat: -23.0004, lng: -43.3659, weight: 3 }, // Barra
  { lat: -22.81, lng: -43.2506, weight: 2 }, // Galeão
  { lat: -22.9122, lng: -43.2302, weight: 2 }, // Maracanã
];

const M_PER_DEG_LAT = 111320;
const HOTSPOT_RADIUS_M = 1500;

function rand() {
  return Math.random();
}

function randomBearing() {
  return rand() * 360;
}

export function clampToRio(p) {
  return {
    lat: Math.min(RIO_BBOX.maxLat, Math.max(RIO_BBOX.minLat, p.lat)),
    lng: Math.min(RIO_BBOX.maxLng, Math.max(RIO_BBOX.minLng, p.lng)),
  };
}

export function randomPointInRio() {
  return {
    lat: RIO_BBOX.minLat + rand() * (RIO_BBOX.maxLat - RIO_BBOX.minLat),
    lng: RIO_BBOX.minLng + rand() * (RIO_BBOX.maxLng - RIO_BBOX.minLng),
  };
}

export function randomHotspot() {
  const total = HOTSPOTS.reduce((sum, h) => sum + h.weight, 0);
  let r = rand() * total;
  for (let i = 0; i < HOTSPOTS.length; i++) {
    r -= HOTSPOTS[i].weight;
    if (r <= 0) return HOTSPOTS[i];
  }
  return HOTSPOTS[0];
}

// Moves a point by meters along a bearing, kept inside the Rio bbox.
export function moveByMeters(p, meters, bearingDeg) {
  const rad = (bearingDeg * Math.PI) / 180;
  const dLat = (meters * Math.cos(rad)) / M_PER_DEG_LAT;
  const dLng = (meters * Math.sin(rad)) / (M_PER_DEG_LAT * Math.cos((p.lat * Math.PI) / 180));
  return clampToRio({ lat: p.lat + dLat, lng: p.lng + dLng });
}

// Uniform point inside a disk of radiusM around a weighted hotspot.
export function randomPointNearHotspot(radiusM) {
  const radius = radiusM === undefined ? HOTSPOT_RADIUS_M : radiusM;
  return moveByMeters(randomHotspot(), radius * Math.sqrt(rand()), randomBearing());
}

// Destination between minM and maxM from p (default 1-4 km).
export function destinationFrom(p, minM, maxM) {
  const lo = minM === undefined ? 1000 : minM;
  const hi = maxM === undefined ? 4000 : maxM;
  return moveByMeters(p, lo + rand() * (hi - lo), randomBearing());
}

export function haversineM(a, b) {
  const R = 6371000;
  const dLat = ((b.lat - a.lat) * Math.PI) / 180;
  const dLng = ((b.lng - a.lng) * Math.PI) / 180;
  const la1 = (a.lat * Math.PI) / 180;
  const la2 = (b.lat * Math.PI) / 180;
  const sLat = Math.sin(dLat / 2);
  const sLng = Math.sin(dLng / 2);
  const h = sLat * sLat + Math.cos(la1) * Math.cos(la2) * sLng * sLng;
  return 2 * R * Math.asin(Math.sqrt(h));
}
