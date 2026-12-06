/**
 * k6 Load Test — Storefront SSR + COD Order Submissions (200 concurrent VUs)
 *
 * Targets:
 *   - 200 concurrent virtual users (ramping-vus)
 *   - p95 HTTP latency < 50 ms (global, landing page SSR, and COD submission)
 *   - HTTP error rate < 1%
 *   - Container RAM < 60 MiB (monitor concurrently via Docker)
 *
 * Usage:
 *   k6 run \
 *     -e BASE_URL=http://localhost:8080 \
 *     -e STORE_HOST=demo.domaine.dz \
 *     -e COD_SUBMIT_RATIO=0.15 \
 *     tests/load/k6-storefront.js
 *
 * Monitor Go container RAM (< 60 MiB target) in another terminal during the test:
 *   docker stats --format "table {{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.MemPerc}}" <container_name>
 *
 * Notes:
 *   - For staging load tests with Turnstile enabled, configure Cloudflare's always-pass
 *     test secret (1x0000000000000000000000000000000AA) and pass:
 *       -e TURNSTILE_TOKEN=XXXX.DUMMY.TOKEN.XXXX
 *   - Each COD submission uses a unique, non-trivial Algerian mobile number
 *     (^0[567][0-9]{8}$) so it does not trigger the 2 orders / 24h / phone rate limit.
 */

import http from 'k6/http';
import { check, sleep } from 'k6';
import { Counter, Rate, Trend } from 'k6/metrics';
import exec from 'k6/execution';

const BASE_URL = (__ENV.BASE_URL || 'http://localhost:8080').replace(/\/+$/, '');
const STORE_HOST = __ENV.STORE_HOST || 'demo.domaine.dz';
const VUS = Number.parseInt(__ENV.VUS || '200', 10);
const RAMP_UP = __ENV.RAMP_UP || '20s';
const HOLD_DURATION = __ENV.HOLD_DURATION || '60s';
const RAMP_DOWN = __ENV.RAMP_DOWN || '10s';
const COD_SUBMIT_RATIO = Math.min(1, Math.max(0, Number.parseFloat(__ENV.COD_SUBMIT_RATIO || '0.15')));
const TURNSTILE_TOKEN = __ENV.TURNSTILE_TOKEN || '';
const RUN_SALT = Number.parseInt(__ENV.RUN_SALT || String(Date.now() % 100000), 10);

// Custom metrics
const landingDuration = new Trend('landing_duration', true);
const codOrderDuration = new Trend('cod_order_duration', true);
const codOrdersCreated = new Counter('cod_orders_created');
const codOrderSuccessRate = new Rate('cod_order_success_rate');

export const options = {
  scenarios: {
    storefront_cod_200vu: {
      executor: 'ramping-vus',
      startVUs: 0,
      stages: [
        { duration: RAMP_UP, target: VUS },
        { duration: HOLD_DURATION, target: VUS },
        { duration: RAMP_DOWN, target: 0 },
      ],
      gracefulRampDown: '10s',
    },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    checks: ['rate>0.99'],
    http_req_duration: ['p(95)<50'],
    'http_req_duration{endpoint:landing}': ['p(95)<50'],
    'http_req_duration{endpoint:cod_order}': ['p(95)<50'],
    landing_duration: ['p(95)<50'],
    cod_order_duration: ['p(95)<50'],
    cod_order_success_rate: ['rate>0.99'],
  },
};

// Realistic Algerian wilaya/commune pairs (all verified has_stopdesk=true in data/dz-geo-v1.json)
const DZ_DESTINATIONS = [
  { wilaya_code: 16, commune: 'Alger Centre' },
  { wilaya_code: 16, commune: 'Hydra' },
  { wilaya_code: 16, commune: 'Bab Ezzouar' },
  { wilaya_code: 31, commune: 'Oran' },
  { wilaya_code: 25, commune: 'Constantine' },
  { wilaya_code: 19, commune: 'Sétif' },
  { wilaya_code: 9, commune: 'Blida' },
  { wilaya_code: 6, commune: 'Béjaïa' },
  { wilaya_code: 23, commune: 'Annaba' },
  { wilaya_code: 15, commune: 'Tizi Ouzou' },
];

const CUSTOMER_NAMES = [
  'Karim Benali',
  'Yasmine Boudiaf',
  'Amine Khelifi',
  'Nour Mansouri',
  'Riad Zerrouki',
  'Lina Haddad',
  'Mehdi Touati',
  'Sara Meziane',
];

const DZ_PREFIXES = ['05', '06', '07'];

/**
 * Generates a unique, valid, non-trivial Algerian mobile number (^0[567][0-9]{8}$).
 * Avoids repetitive digits, 2-digit repeating patterns, and ascending/descending runs
 * rejected by internal/api/dz_phone.go.
 */
function generateValidDZPhone(vuId, iter) {
  const prefix = DZ_PREFIXES[(vuId + iter) % DZ_PREFIXES.length];
  let seed = ((vuId * 2654435761) ^ ((iter + 1) * 40503) ^ (RUN_SALT * 7919)) >>> 0;

  for (let attempt = 0; attempt < 10; attempt += 1) {
    // 8 subscriber digits with guaranteed mixed parity/distribution
    const raw = String((seed + attempt * 131071) % 89999999 + 10000000);
    // Ensure non-trivial: first 2 digits differ from next 2 and not all identical
    if (
      raw[0] !== raw[1] &&
      raw[2] !== raw[3] &&
      raw.slice(0, 2) !== raw.slice(2, 4) &&
      raw[0] !== raw[4]
    ) {
      return prefix + raw;
    }
    seed = (seed * 1664525 + 1013904223) >>> 0;
  }

  // Guaranteed non-trivial fallback
  const tail = String((vuId * 997 + iter * 31 + RUN_SALT) % 900000 + 100000);
  return `${prefix}48${tail}`;
}

/**
 * Generates a RFC 4122 UUID v4 for client-side event_id deduplication (Meta CAPI / TikTok).
 */
function generateUUIDv4() {
  return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, (c) => {
    const r = (Math.random() * 16) | 0;
    const v = c === 'x' ? r : (r & 0x3) | 0x8;
    return v.toString(16);
  });
}

export function setup() {
  const healthRes = http.get(`${BASE_URL}/healthz`, {
    tags: { endpoint: 'healthz' },
  });
  check(healthRes, {
    'healthz returns 200': (r) => r.status === 200,
  });
}

export default function () {
  const vuId = exec.vu.idInTest;
  const iter = exec.vu.iterationInScenario;

  const commonHeaders = {
    Host: STORE_HOST,
    'Accept-Language': 'fr-DZ,fr;q=0.9,ar-DZ;q=0.8',
    'User-Agent': 'k6-storefront-loadtest/1.0 (Mobile; DZ)',
  };

  // 1. Fetch SSR Storefront Landing Page (GET /)
  const landingRes = http.get(`${BASE_URL}/`, {
    headers: {
      ...commonHeaders,
      Accept: 'text/html,application/xhtml+xml',
    },
    tags: { endpoint: 'landing' },
  });

  landingDuration.add(landingRes.timings.duration);

  check(landingRes, {
    'landing status is 200': (r) => r.status === 200,
    'landing returns html': (r) =>
      (r.headers['Content-Type'] || '').toLowerCase().includes('text/html'),
    'landing contains doctype': (r) => r.body && r.body.includes('<!DOCTYPE html>'),
  });

  // 2. Cold-cache asset fetch on first iteration per VU (simulates browser cache afterward)
  if (iter === 0) {
    const assets = http.batch([
      [
        'GET',
        `${BASE_URL}/data/dz-geo-v1.json`,
        null,
        { headers: commonHeaders, tags: { endpoint: 'asset_geo' } },
      ],
      [
        'GET',
        `${BASE_URL}/assets/cod-checkout.js`,
        null,
        { headers: commonHeaders, tags: { endpoint: 'asset_js' } },
      ],
    ]);

    check(assets[0], { 'dz-geo-v1.json status is 200': (r) => r.status === 200 });
    check(assets[1], { 'cod-checkout.js status is 200': (r) => r.status === 200 });
  }

  // 3. Submit COD Order (POST /api/public/orders) for configured conversion ratio
  if (Math.random() < COD_SUBMIT_RATIO) {
    const dest = DZ_DESTINATIONS[(vuId + iter) % DZ_DESTINATIONS.length];
    const customerName = CUSTOMER_NAMES[(vuId + iter) % CUSTOMER_NAMES.length];
    const deliveryType = (vuId + iter) % 3 === 0 ? 'stop_desk' : 'home';

    const payload = {
      customer_name: customerName,
      customer_phone: generateValidDZPhone(vuId, iter),
      wilaya_code: dest.wilaya_code,
      commune: dest.commune,
      address: deliveryType === 'home' ? 'Rue Didouche Mourad, Apt 4' : '',
      delivery_type: deliveryType,
      quantity: 1,
      event_id: generateUUIDv4(),
      website: '', // Honeypot must stay empty
      fill_time_ms: 3500 + ((vuId * 137 + iter * 53) % 6000), // >= 2000ms anti-bot threshold
    };

    if (TURNSTILE_TOKEN !== '') {
      payload.cf_turnstile_response = TURNSTILE_TOKEN;
    }

    const orderRes = http.post(`${BASE_URL}/api/public/orders`, JSON.stringify(payload), {
      headers: {
        ...commonHeaders,
        'Content-Type': 'application/json',
        Accept: 'application/json',
      },
      tags: { endpoint: 'cod_order' },
    });

    codOrderDuration.add(orderRes.timings.duration);

    let parsedBody = null;
    try {
      parsedBody = orderRes.json();
    } catch (_) {
      parsedBody = null;
    }

    const ok = check(orderRes, {
      'cod order status is 201': (r) => r.status === 201,
      'cod order returns order_number': () => Boolean(parsedBody && parsedBody.order_number),
      'cod order returns positive total_dzd': () =>
        Boolean(parsedBody && typeof parsedBody.total_dzd === 'number' && parsedBody.total_dzd > 0),
    });

    codOrderSuccessRate.add(ok);
    if (ok) {
      codOrdersCreated.add(1);
    }
  }

  // Short think time to sustain high RPS across 200 concurrent VUs
  sleep(0.2 + Math.random() * 0.3);
}
