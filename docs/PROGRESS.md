# Progress

Plan: docs/superpowers/plans/2026-12-11-implement-dashboards.md
Plan (connected clients): docs/superpowers/plans/2026-12-12-add-connected-clients.md
Plan (system resources): docs/superpowers/plans/2026-12-13-add-system-resources-usage.md
Plan (network graphs): docs/superpowers/plans/2026-12-13-add-network-usage-graphs.md

## Current
- Task: Network usage graphs (Network page with 24 h and 30 d per-interface traffic graphs)
- Next step: real router verification and screenshots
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
| 2026-12-13 | Network 1 – Graphing rules | 8471d61 | `Client.GraphingInterfaces` reads `/tool/graphing/interface`, real fixture, fake router |
| 2026-12-13 | Network 2 – Bucket helpers | b43f2fb | generic `place`/`prune`/`clean` shared by resource and traffic histories |
| 2026-12-13 | Network 3 – Traffic history | 5f79a6e | `TrafficHistory`: 5 min / 2 h byte buckets per interface |
| 2026-12-13 | Network 4 – Persistence | 796e7e6 | `trafficHistory` in state.json (optional, version stays 1), sanitize on import |
| 2026-12-13 | Network 5 – Collector | 1292e7b | records graphed interfaces each poll from existing counter deltas |
| 2026-12-13 | Network 6 – API | 35db4f9 | `GET /api/network/history` |
| 2026-12-13 | Network 7 – UI | 2913620 | two graphs with per-interface toggles on the Network page |
| 2026-12-13 | Network Review fixes | 35a794e, a02b8b1 | live interfaces first for the 16 slots, rules refetch every 12 ticks with one warning per failure streak, loaded selection kept until rules are read, gaps over 600 s not recorded, sanitised imports, system graph joins kept, toggle groups labelled; app.js 22.8 KB (budget 26 KB), app.css 14.6 KB of 15 KB |
| 2026-12-13 | Network 8 – Seed tool | 0e93143 | seedhistory also writes traffic history for screenshots |
| 2026-12-13 | Network 9 – Docker smoke | eff5916 | smoke checks `/api/network/history` and traffic history surviving restart; passed, image 10.6 MB |
| 2026-12-13 | Network 10 – Real router / screenshots | – (no code change) | arm/v5 image (QEMU). Seeded: 288 daily / 359 monthly points per interface, toggles hide lines and rescale the y axis, mobile layout OK, System page unchanged. Real router (15 min 48 s): series = enabled graphing rules (lan_bridge, lte1, vlan10, vlan20, wan_eth1), wan_eth1 bucket bytes match rx30d, history survives restart. Screenshots in docs/proof/screenshots (real ones kept out of git); log in docs/proof/api/network-proof.log |
| 2026-12-13 | Network 11 – Documentation | 74d3412, 33dd3cd, 3eb31e1 | OVERVIEW, IMPLEMENTATION, DEPLOYMENT, PROGRESS |
| 2026-12-13 | Network 12 – Persist interval | (this commit) | default `PERSIST_INTERVAL` (and compose fallback) raised from 10m to 30m to limit flash wear on the hEX S (state.json up to ~650 KB); docs updated |
