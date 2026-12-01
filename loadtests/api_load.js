import http from "k6/http";
import { check, group, sleep } from "k6";

export const options = {
  stages: [
    { duration: "1m", target: 25 },
    { duration: "3m", target: 100 },
    { duration: "2m", target: 200 },
    { duration: "1m", target: 0 },
  ],
  thresholds: {
    http_req_failed: ["rate<0.01"],
    http_req_duration: ["p(95)<750", "p(99)<1500"],
  },
};

const BASE_URL = __ENV.BASE_URL || "https://api.opsway.eu";
const STATUS_DOMAIN = __ENV.STATUS_DOMAIN || "status.opsway.eu";
const API_TOKEN = __ENV.API_TOKEN || "";
const TEAM_ID = __ENV.TEAM_ID || "1";

export default function () {
  group("public endpoints", () => {
    const health = http.get(`${BASE_URL}/v1/healthz`);
    check(health, { "health 200": (r) => r.status === 200 });

    const statusPage = http.get(
      `${BASE_URL}/v1/public/status-pages/${encodeURIComponent(STATUS_DOMAIN)}`
    );
    check(statusPage, { "status page 200": (r) => r.status === 200 });
  });

  if (API_TOKEN) {
    const params = {
      headers: {
        Authorization: `Bearer ${API_TOKEN}`,
      },
    };

    group("authenticated team endpoints", () => {
      const monitors = http.get(
        `${BASE_URL}/v1/teams/${TEAM_ID}/monitors?offset=0&limit=50`,
        params
      );
      check(monitors, { "monitors 200": (r) => r.status === 200 });

      const incidents = http.get(
        `${BASE_URL}/v1/teams/${TEAM_ID}/incidents?resolved=false&offset=0&limit=50`,
        params
      );
      check(incidents, { "incidents 200": (r) => r.status === 200 });

      const reports = http.get(
        `${BASE_URL}/v1/teams/${TEAM_ID}/reports`,
        params
      );
      check(reports, { "reports 200": (r) => r.status === 200 });
    });
  }

  sleep(0.5);
}
