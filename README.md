# mikroarm5-dashboards

A tiny Go web app that runs as a container on 32-bit ARMv5-based MikroTik devices (developed on a hEX S running RouterOS 7). It reads the router's REST API to display hardware stats and basic network-related information geared toward home users.

![Dashboard on a real hEX S](docs/home-screen.png)

## Features

- User + passworda authorization, support for https connection to router's API
- Optional HTTPS for the dashboards themselves (`DASHBOARD_HTTPS=true`), with a self-signed certificate generated in memory or your own certificate
- Main Dashboard with live informations: hardware stats, live traffic, connected clients, WAN status (online/offline, uptime, outages)
- Network tab with average and peak (95th percentile) traffic graphs, and list of Router interfaces
- Logs tab with the live system log of the router (Time, Topics, Message as in WinBox, oldest first), refreshed every poll, with a search by message; follows the newest line unless you scroll up
- Clients tab with currently connected Wired and Wireless clients: name and MAC, IPv4 and IPv6 address, DHCP or static address, Active/Inactive status with last seen time; click a client for its details page with a 30-day traffic graph (2 h averages)
- Hardware tab with historical data from last 30 days regarding CPU, memory and disk usage


## Quick start

```
./scripts/build-image.sh          # needs Docker buildx; writes dist/mikroarm5-dashboards-armv5.tar (~10 MB)
# or push to a registry instead (after `docker login`), for the router to pull:
IMAGE=docker.io/<user>/mikroarm5-dashboards ./scripts/publish.sh   # :<git describe> + :latest
```

Then follow [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md): enable containers, create a read-only REST user, create veth/bridge, set env vars, upload the tar (or pull from the registry), `/container/add`, `/container/start`.

Required environment: `DASHBOARD_USER`, `DASHBOARD_PASSWORD`, `ROUTER_USER`, `ROUTER_PASSWORD`. Optional: `DASHBOARD_HTTPS`, `ROUTER_ADDRESS`, `ROUTER_SCHEME`, `ROUTER_INSECURE_TLS`, `LISTEN_ADDR`, `DATA_DIR`, `POLL_INTERVAL`, `PERSIST_INTERVAL`, `RETENTION_CHECK_INTERVAL`, `TZ` (details in [docs/IMPLEMENTATION.md](docs/IMPLEMENTATION.md)).

## Development

```
go test ./... -race
go vet ./...
./scripts/docker-smoke.sh         # armv5 image under QEMU against a fake router

# local run against the fake RouterOS
go run ./cmd/fakerouteros &       # listens on :18080, user/pass admin/admin
DASHBOARD_USER=dev DASHBOARD_PASSWORD=dev ROUTER_USER=admin ROUTER_PASSWORD=admin \
  ROUTER_ADDRESS=127.0.0.1:18080 DATA_DIR=./data LISTEN_ADDR=:8080 go run ./cmd/mikroarm5-dashboards

# 30 days of synthetic System page history for screenshots (overwrites state.json; run while the app is stopped)
go run ./cmd/seedhistory -dir ./data
```

## Local test stack (Docker Compose)

```sh
docker compose up --build        # app + fake RouterOS, http://127.0.0.1:8080 (admin / admin)
DASHBOARD_HTTPS=true docker compose up --build   # same over https://127.0.0.1:8080 (self-signed)
docker compose down -v           # stop and drop the data volume

# against a real router (credentials come from your shell, never from a file)
ROUTER_ADDRESS=192.168.88.1 ROUTER_USER=<user> ROUTER_PASSWORD=<password> \
  docker compose up --build --no-deps dashboards
```

The app runs as `linux/arm/v5` under QEMU by default. Set `PLATFORM=linux/arm64` for a faster native build. See the header of `compose.yaml` for all overridable variables.

## Docs

- [docs/OVERVIEW.md](docs/OVERVIEW.md) - purpose and features
- [docs/IMPLEMENTATION.md](docs/IMPLEMENTATION.md) - architecture, API, persistence, limitations
- [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) - RouterOS 7.25 setup and troubleshooting

Security: failed logins are throttled per client IP (5 failures per 15 minutes, then `429`; each failure also waits ~300 ms), sessions are in memory and there is one shared account; expose it on the LAN only. With `DASHBOARD_HTTPS=true` the login and session cookie travel over TLS (see [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md#https-for-the-dashboards)).

## Contributions

I do not plan to heavily invest in the development of this project, nor will I spend much time here discussing features, though I might occasionally accept contributions. If you want to see certain features tailored to your needs, I encourage you to fork it. 

It's MIT-licensed, feel free to take it, and make it your own.

## Credits & disclaimers

This app has been designed and scoped by human ([me](https://github.com/mjaniszew)), but implemented using AI.

This project was heavily inspired by [MicroDash](https://github.com/SecOps-7/MikroDash). In fact, the UI is a direct visual clone. I originally wanted to use MikroDash, but because it doesn't support the ARMv5 architecture of the MikroTik hEX S (2025), I built my own lightweight Go web app in a minimal container to cover my basic needs without extra bells and whistles. Be sure to check out MikroDash and give kudos to its creator for their tremendous work.

## Licence

This project is MIT Licenced (see [LICENCE](./LICENSE)). Feel free to use and modify it as you wish.
