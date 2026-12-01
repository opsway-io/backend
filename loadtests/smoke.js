import http from "k6/http";
import { check, sleep } from "k6";

export const options = {
  vus: 5,
  duration: "30s",
  thresholds: {
    http_req_failed: ["rate<0.01"],
    http_req_duration: ["p(95)<500", "p(99)<1000"],
  },
};

const BASE_URL = __ENV.BASE_URL || "https://api.opsway.eu";
const STATUS_DOMAIN = __ENV.STATUS_DOMAIN || "status.opsway.eu";

export default function () {
  const healthRes = http.get(`${BASE_URL}/v1/healthz`);
  check(healthRes, {
    "health status is 200": (r) => r.status === 200,
  });

  const jwksRes = http.get(`${BASE_URL}/.well-known/jwks.json`);
  check(jwksRes, {
    "jwks status is 200": (r) => r.status === 200,
    "jwks returns keys": (r) => r.body && r.body.includes("keys"),
  });

  const statusRes = http.get(
    `${BASE_URL}/v1/public/status-pages/${encodeURIComponent(STATUS_DOMAIN)}`
  );
  check(statusRes, {
    "public status page is 200": (r) => r.status === 200,
  });

  sleep(1);
}
