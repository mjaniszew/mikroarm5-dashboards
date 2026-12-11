# mikroarm5-dashboards

A tiny, stdlib-only Go web app that runs as a container on MikroTik devices based on 32-bit ARMv5 (developed on a hEX S, RouterOS 7.25). It reads the router's REST API and shows hardware stats (CPU, memory, disk, temperature), live RX/TX rates, WAN totals, and per-interface 30-day traffic totals, behind a login page.

![Dashboard on a real hEX S](docs/proof/screenshots/real/home.png)

## Quick start

```
./scripts/build-image.sh          # needs Docker buildx; writes dist/mikroarm5-dashboards-armv5.tar (~10 MB)
```

Then follow [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md): enable containers, create a read-only REST user, create veth/bridge, set env vars, upload the tar, `/container/add`, `/container/start`.

Required environment: `DASHBOARD_USER`, `DASHBOARD_PASSWORD`, `ROUTER_USER`, `ROUTER_PASSWORD`. Optional: `ROUTER_ADDRESS`, `ROUTER_SCHEME`, `ROUTER_INSECURE_TLS`, `LISTEN_ADDR`, `DATA_DIR`, `POLL_INTERVAL`, `PERSIST_INTERVAL`, `TZ` (details in [docs/IMPLEMENTATION.md](docs/IMPLEMENTATION.md)).

## Development

```
go test ./... -race
go vet ./...
./scripts/docker-smoke.sh         # armv5 image under QEMU against a fake router

# local run against the fake RouterOS
go run ./cmd/fakerouteros &       # listens on :18080, user/pass admin/admin
DASHBOARD_USER=dev DASHBOARD_PASSWORD=dev ROUTER_USER=admin ROUTER_PASSWORD=admin \
  ROUTER_ADDRESS=127.0.0.1:18080 DATA_DIR=./data LISTEN_ADDR=:8080 go run ./cmd/mikroarm5-dashboards
```

## Docs

- [docs/OVERVIEW.md](docs/OVERVIEW.md) - purpose and features
- [docs/IMPLEMENTATION.md](docs/IMPLEMENTATION.md) - architecture, API, persistence, limitations
- [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) - RouterOS 7.25 setup and troubleshooting
- [docs/PROGRESS.md](docs/PROGRESS.md) - development log

Security: no login rate limiting and in-memory sessions; expose it on the LAN only.
