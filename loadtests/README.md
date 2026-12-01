# Opsway Backend k6 Load Tests

High-volume load and smoke testing scripts using [k6](https://k6.io/).

## Scripts

- `smoke.js` — Lightweight 5-VU / 30s verification of `/v1/healthz`, `/.well-known/jwks.json`, and public status pages.
- `api_load.js` — Ramping load test up to 200 VUs exercising public endpoints and (when `API_TOKEN` is supplied) authenticated monitor, incident, and report endpoints.

## Running Locally

```bash
# Smoke test against production or local API
k6 run -e BASE_URL=https://api.opsway.eu loadtests/smoke.js

# Full load test with authenticated team endpoints
k6 run \
  -e BASE_URL=https://api.opsway.eu \
  -e TEAM_ID=1 \
  -e API_TOKEN=opsway_... \
  loadtests/api_load.js

# Or via Docker (no local k6 install required)
docker run --rm -i grafana/k6 run -e BASE_URL=https://api.opsway.eu - < loadtests/smoke.js
```
