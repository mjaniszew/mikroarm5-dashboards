# Progress

Plan: docs/superpowers/plans/2026-12-11-implement-dashboards.md
Plan (connected clients): docs/superpowers/plans/2026-12-12-add-connected-clients.md
Plan (system resources): docs/superpowers/plans/2026-12-13-add-system-resources-usage.md

## Current
- Task: System resources history (System page with daily/weekly/monthly CPU, memory and disk graphs)
- Next step: final review
- Blockers: none

## Log
| Date | Task | Commit | Notes |
|---|---|---|---|
| 2026-12-11 | 1 – Scaffolding | 8703b90 | go module, main stub, armv5 build verified |
| 2026-12-11 | 2 – Config | 5d5c07c | env config, tests pass |
| 2026-12-11 | 3 – RouterOS client | 6d3c7cf | REST client, fake server, real fixtures |
| 2026-12-11 | 4 – Storage | 0ded8e0 | atomic JSON persistence |
| 2026-12-11 | 5 – Stats state + collector | e7a4dcf, c28c5d0 | state, collector, rates, WAN, 30-day totals; race-clean |
| 2026-12-11 | 6 – Auth | 9bd44bd | in-memory sessions, constant-time creds, middleware |
| 2026-12-11 | 7 – HTTP server, API, pages, main wiring | a717de4, 0e4c76b, see git log | JSON API, pages, embedded assets, main + fakerouteros; manual check OK |
| 2026-12-11 | 8 – UI styling | ef1173f, 93bc6a0, cef3f19, f021c89, 67fd189 | dark theme, SVG gauges/chart/bars, styled table + settings; app.css 12.2KB, app.js 13.8KB; screenshots in docs/proof/screenshots |
| 2026-12-11 | 9 – Dockerfile + smoke test | 65bc58b | scratch armv5 image 10.0MB, tar 3.9MB, smoke passes under QEMU; archive is hybrid docker/OCI format |
| 2026-12-11 | 9b – RouterOS archive format | 65c57dd | build-image.sh converts the buildx output to the classic docker-save layout (scripts/to-classic-archive.py); verified with docker load + run |
| 2026-12-11 | 10 – Real-router verification | (this commit) | armv5 image (QEMU) against the test router: real data on all pages, screenshots in docs/proof/screenshots/real, API in docs/proof/api/real; embedded tzdata so TZ env works in scratch |
| 2026-12-11 | 11 – Documentation | see git log | IMPLEMENTATION.md, DEPLOYMENT.md (checked against manual.mikrotik.com), README |
| 2026-12-11 | Review fixes | see git log (`fix(...)` commits) | unique temp + mutex + dir fsync + quarantine, LastCounters cleanup, non-fatal health, login throttling, reboot detection, server timeouts, lighter router polling; race tests and smoke pass |
| 2026-12-11 | Final verification | (this commit) | tests -race, vet, gofmt clean; smoke passed; final armv5 image re-verified against the test router (11 interfaces, temp 53 °C, TZ honoured, state.json on stop). Ready for user deployment. |
| 2026-12-12 | Clients 1–2 – RouterOS client + fake | 90fa24a, 7794f31 | `Clients()` with six GETs, scrubbed real fixtures, fake router serves client tables |
| 2026-12-12 | Clients 3–6 – Merge, accounting, persistence, collector | a188247, eba18aa, 5dd8db6, 2af6cc3 | MAC-keyed merge, conntrack deltas, `clientDaily` + `wirelessInterfaces` in state.json |
| 2026-12-12 | Clients 7–8 – API + UI | 0b83b67, e26d85d | `/api/clients`, dashboard counts, Clients page, home tile, wireless AP setting |
| 2026-12-12 | Clients 9 – Docker smoke | 8e94686 | smoke passes (armv5 image 10.5MB): wired+wireless clients, rxBps>0, counts match, wireless setting + clientDaily survive restart; screenshots clients.png, clients-no-wireless.png, home.png, settings.png |
| 2026-12-12 | Clients 10 – Real router | 9a93e69 | 7 wired + 7 wireless (wireless = ether3_ap); scrubbed API + log in docs/proof/api/real. Cross-check: every bound lease is listed; not listed by design: 3 `waiting` leases, 1 bridge MAC without IP on ether3_ap, 1 ARP-only vlan20 neighbour without lease, gateways on lte1/wan_eth1. Two leased clients without a bridge host entry show `lan_bridge` and count as wired. Real screenshots kept out of git pending user approval. |
| 2026-12-12 | Clients 11 – Documentation | (this commit) | OVERVIEW, IMPLEMENTATION, DEPLOYMENT, README |
| 2026-12-12 | Clients addendum – lease-first merge and bridge ports | see git log (`fix(routeros)`, `fix(stats)`, `docs:`) | Fixes the Apple Watch behind ether3_ap shown as wired on `lan_bridge`: bound leases are primary, interface is a bridge port only (Wi-Fi, current host, remembered `clientPorts`), never a bridge or the ARP interface; VLAN from the lease's DHCP server; static-ARP clients need a bridge port. Smoke test and real-router re-run not done yet (Task C). |
| 2026-12-13 | System 1 – History series | c2a2da3 | `History` with independent 5m/30m/2h series over 24h/7d/30d, bucket count + sums |
| 2026-12-13 | System 2 – Persistence | ebb4d39 | `resourceHistory` in state.json (optional, version stays 1), sanitize on import |
| 2026-12-13 | System 3 – Collector sampling | 02db537 | `/system/resource` sample on every successful poll; failed poll records nothing |
| 2026-12-13 | System 4 – Fake router | 98497a1 | `Advance()` varies free memory and free disk |
| 2026-12-13 | System 5 – API | 4a43952 | `GET /api/system/history` |
| 2026-12-13 | System 6 – System page | 3ba919c | `/system` page and nav entry |
| 2026-12-13 | System 7 – Graphs | 651f5e7 | nine SVG graphs with gaps, max/average/current summaries, 60 s refresh |
| 2026-12-13 | System Review fixes – history | 3a8e813 | clock correction (backward > 2 steps truncates future buckets), UTC alignment, CPU clamp |
| 2026-12-13 | System Review fixes – UI | 974b04d | chart edge cases, static asset budget test (app.js <= 20 KB, app.css <= 15 KB) |
| 2026-12-13 | System 8 – Seed tool | f9e0597 | dev tool writing 30 days of synthetic history for screenshots |
| 2026-12-13 | System 8 – Docker smoke | 5f1e659 | smoke checks `/api/system/history`, `/system`, `resourceHistory` in state.json and history surviving restart |
| 2026-12-13 | System 8a – Interval wiring | ef66c45 | compose fallback `PERSIST_INTERVAL` 10m; tests that `POLL_INTERVAL`/`PERSIST_INTERVAL` from env take effect |
| 2026-12-13 | System 11 – Documentation | (this commit) | OVERVIEW, IMPLEMENTATION, DEPLOYMENT, README, PROGRESS |
