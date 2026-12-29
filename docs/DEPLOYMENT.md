# Deployment on MikroTik hEX S (RouterOS 7.25)

Target: hEX S (E60iUGS, `architecture-name=arm`, 128 MB flash, 512 MB RAM), RouterOS 7.25.x. Commands use the RouterOS 7.25 syntax (`/container/mounts` and `/container/envs` lists referenced with `mountlists=` / `envlists=`; `available-from` on services). Replace everything in `<angle brackets>` with your own values and never reuse the placeholder passwords.

Addressing used below (change if it clashes with your LAN):

| Item | Value |
|---|---|
| Container subnet | `172.17.0.0/24` |
| Bridge (router side, also `ROUTER_ADDRESS`) | `172.17.0.1` |
| Container veth | `172.17.0.2/24`, gateway `172.17.0.1` |
| Router LAN address (example) | `192.168.88.1` |

## 1. Prerequisites

1. Build the image on your computer (needs Docker with buildx):

   ```
   ./scripts/build-image.sh
   ```

   Upload `dist/mikroarm5-dashboards-armv5.tar` (classic docker-save layout, about 10 MB). `dist/mikroarm5-dashboards-armv5-oci.tar` is a fallback.

   Alternatively, publish the image to a registry and let the router pull it (see "Publishing to a registry" in step 6):

   ```
   docker login                       # or: docker login ghcr.io, docker login registry.example.com
   IMAGE=docker.io/<user>/mikroarm5-dashboards ./scripts/publish.sh                    # :<git describe> + :latest
   IMAGE=docker.io/<user>/mikroarm5-dashboards ./scripts/publish.sh --version v1.0.0  # chosen tag + :latest
   IMAGE=docker.io/<user>/mikroarm5-dashboards ./scripts/publish.sh --version v1.0.0 --no-latest
   ```

   `publish.sh` builds the `linux/arm/v5` image with `docker buildx build --pull --push`, tags it `<version>` (default `git describe --always --dirty`, as `build-image.sh`; a `-dirty` version prints a warning) and `latest` unless `--no-latest`. `IMAGE` is required; the script must be executed, not sourced.
2. Install the `container` package: download the "Extra packages" archive for `arm` matching your RouterOS version from mikrotik.com/download, upload `container-7.25.x-arm.npk` to the router, then reboot:

   ```
   /system/reboot
   ```
3. Enable container mode in device-mode (requires physical access):

   ```
   /system/device-mode/update container=yes
   ```

   Then confirm within 5 minutes by pressing the reset/mode button on the router, or by cutting power (cold reboot). A regular software reboot cancels the request. Verify afterwards:

   ```
   /system/device-mode/print
   ```
4. Storage: the hEX S has 128 MB flash and a USB port. MikroTik recommends keeping container data on an attached disk rather than built-in flash. This app needs very little (image extraction about 10 MB, state file a few hundred KB at most), so internal flash works, but a USB stick (`disk1`) is preferable if you have one because state is rewritten every 30 minutes by default. Paths below use `disk1/...`; for internal flash use plain directory names such as `containers/mikroarm5-dashboards`. Check free space:

   ```
   /system/resource/print
   /disk/print
   ```

## 2. Read-only REST account

The REST API needs both the `rest-api` and `api` policies (without `api` requests fail with `500 not allowed`), plus `read` for the data. Do not give `write`, `sensitive`, `policy` or `test`.

```
/user/group/add name=dashboards-ro policy=read,api,rest-api
/user/add name=mikroarm5 group=dashboards-ro password=<router-api-password> address=172.17.0.0/24
```

`address=` on the user rejects logins from anywhere but the container subnet (such requests get `401`). Use these credentials as `ROUTER_USER` / `ROUTER_PASSWORD`.

The home WAN status tile needs nothing extra either: with a WAN list set, the app also reads `/ip/route` (IPv4 default routes), `/ip/dhcp-client` and `/system/clock`, all covered by `read`. An interface is offline when it is disabled, its link is down, its DHCP client has no lease, or all of its enabled default routes are inactive (for example `check-gateway` failed); standby routes with a higher distance are fine. Only IPv4 default routes are checked, and routes that netwatch scripts disable are ignored, so such setups are judged by link and DHCP only.

The `read` policy is also enough for the Clients page: it covers every table the app reads (`/ip/dhcp-server/lease`, `/ip/arp`, `/interface/bridge/host`, `/interface/vlan`, `/interface/wifi/registration-table` and `/ip/firewall/connection`). No router configuration change is needed for per-client traffic; FastTracked bytes are already included in the connection counters.

The Logs page needs nothing extra either: it reads the memory log (`/log`), which only needs `read` (verified on a hEX S with RouterOS 7.25.3 using the built-in `read` group). The router is asked only while the page is open, once per `POLL_INTERVAL` (about 130 KB for the default 1000 lines), and the log is never stored by the app. The app's own REST sessions show up in that log as `system, info, account` lines (`user mikroarm5 logged in from 172.17.0.2 via rest-api`), as they already did before this page existed.

The System page graphs need nothing extra either: the app samples `/system/resource` (already covered by `read`) on every poll and keeps its own history, because RouterOS does not expose Graphing data through the API. RouterOS Graphing (`/tool/graphing`) does not need to be enabled.

The Network page graphs follow the Graphing rules of the router: the app reads `/tool/graphing/interface` (covered by `read`) and graphs the interfaces of the enabled rules. With no enabled rule, or an enabled rule for `all`, every interface except loopback is graphed (max 16). To limit the graphs, add rules for the interfaces you want, for example `/tool/graphing/interface/add interface=wan_eth1`. The rules are re-read about once a minute. Only the rules are read; Graphing itself does not need to run.

## 3. Web service for REST, restricted to the container subnet

REST is served by the `www` (HTTP) or `www-ssl` (HTTPS) service. In RouterOS 7.25 the property is `available-from` (the old `address=` is a deprecated alias).

```
/ip/service/set www disabled=no available-from=172.17.0.0/24
/ip/service/print where name~"www"
```

Notes:

- With `available-from=172.17.0.0/24`, LAN clients and WebFig on port 80 are no longer reachable on `www`; use `www-ssl`/Winbox/SSH for management. If you need WebFig on HTTP too, run `www` on a different port for REST (`/ip/service/set www port=8081`) and set `ROUTER_ADDRESS=172.17.0.1:8081`, or move management to `www-ssl`.
- REST over plain HTTP exposes credentials to anyone who can sniff that segment. Here the traffic stays on the internal bridge between the router and the container, but for a stricter setup use HTTPS: set up a certificate on `www-ssl`, `/ip/service/set www-ssl disabled=no available-from=172.17.0.0/24 certificate=<cert>`, and run the container with `ROUTER_ADDRESS=172.17.0.1`, `ROUTER_SCHEME=https`, and `ROUTER_INSECURE_TLS=true` if the certificate is self-signed.
- `/ip/service/webserver` has `rest-plain` and `rest-secure` switches; if requests get `403 Forbidden`, check `/ip/service/webserver/print` and make sure REST is enabled for the protocol you use.
- The router firewall must allow the container subnet to reach the router itself (input chain). The default hEX S config allows input only from the LAN list; if requests time out, add an accept rule for `172.17.0.0/24` before the final drop:

  ```
  /ip/firewall/filter/add chain=input action=accept src-address=172.17.0.0/24 dst-port=80 protocol=tcp comment="mikroarm5-dashboards REST" place-before=0
  ```

  Adjust `place-before` so the rule lands above any drop rule (`/ip/firewall/filter/print`).

## 4. Networking

```
/interface/veth/add name=veth-dash address=172.17.0.2/24 gateway=172.17.0.1
/interface/bridge/add name=containers
/ip/address/add address=172.17.0.1/24 interface=containers
/interface/bridge/port/add bridge=containers interface=veth-dash
```

The container only talks to the router (REST) and to your browser, so no internet access and no masquerade rule are needed. (If you later want the container to reach the internet, add `/ip/firewall/nat/add chain=srcnat action=masquerade src-address=172.17.0.0/24`.)

Expose the dashboard on the LAN with a dst-nat (alternatively browse straight to `http://172.17.0.2:8080` from a host that can route to the container subnet):

```
/ip/firewall/nat/add chain=dstnat action=dst-nat protocol=tcp dst-port=8080 in-interface-list=LAN to-addresses=172.17.0.2 to-ports=8080 comment="mikroarm5-dashboards"
/ip/firewall/filter/add chain=forward action=accept protocol=tcp dst-address=172.17.0.2 dst-port=8080 in-interface-list=LAN comment="mikroarm5-dashboards" place-before=0
```

Adjust `place-before` to sit above the default `drop invalid`/`drop not dst-nat` rules if needed. The dashboard is then at `http://192.168.88.1:8080`. Do not expose it on the WAN: login is only throttled per IP (5 failures per 15 minutes).

## 5. Mounts and environment

```
/container/mounts/add list=MOUNT_DASH src=disk1/mikroarm5-data dst=/data
/container/envs/add list=ENV_DASH key=DASHBOARD_USER value=<dashboard-user>
/container/envs/add list=ENV_DASH key=DASHBOARD_PASSWORD value=<dashboard-password>
/container/envs/add list=ENV_DASH key=ROUTER_USER value=mikroarm5
/container/envs/add list=ENV_DASH key=ROUTER_PASSWORD value=<router-api-password>
/container/envs/add list=ENV_DASH key=ROUTER_ADDRESS value=172.17.0.1
/container/envs/add list=ENV_DASH key=TZ value=Europe/Warsaw
```

Optional: `DASHBOARD_HTTPS` (see [HTTPS for the dashboards](#https-for-the-dashboards)), `ROUTER_SCHEME`, `ROUTER_INSECURE_TLS`, `POLL_INTERVAL`, `PERSIST_INTERVAL`, `RETENTION_CHECK_INTERVAL` (see `docs/IMPLEMENTATION.md`). `POLL_INTERVAL` (default `5s`) is how often the app polls the router and also how often the pages refresh; `1s` works on a hEX S but adds router load (about ten REST calls per poll), so keep `5s` unless you need faster updates. `PERSIST_INTERVAL` (default `30m`, also the `compose.yaml` fallback; chosen to limit flash wear, lower it if you keep data on a USB stick) controls how often `state.json` is written, which covers the 30-day totals, settings, the System page history (max 30 days, about 65 KB) and the Network page traffic history (max 30 days, about 180 KB for 5 graphed interfaces, at most about 580 KB). `RETENTION_CHECK_INTERVAL` (default `24h`, also the `compose.yaml` fallback) is how often the app deletes data older than 30 days (also once at start; `state.json` is only rewritten when something was removed), so the defaults need no change. Set `TZ` to your timezone; it defines when the daily buckets for the 30-day totals roll over. The `src` directory is created on first use. Env values are readable by anyone with `/container/envs` access (`full` users), so use strong unique passwords.

### HTTPS for the dashboards

To serve the dashboards over HTTPS instead of plain HTTP (same port 8080, so the dst-nat and filter rules from step 4 stay as they are):

```
/container/envs/add list=ENV_DASH key=DASHBOARD_HTTPS value=true
```

The dashboard is then at `https://192.168.88.1:8080`. Plain `http://` on that port gets `400 Client sent an HTTP request to an HTTPS server`.

- **Default: self-signed certificate in memory.** On every start the app generates a new self-signed certificate (ECDSA P-256) and never writes it to flash. The browser shows a warning ("Your connection is not private" / "Potential Security Risk"); accept it once per restart. To make sure you are talking to the container, compare the SHA-256 fingerprint in the browser's certificate viewer with the `"msg":"https certificate"` line in `/log/print where topics~"container"` (`"source":"generated","sha256":"AB:CD:..."`).
- **Optional: your own certificate.** Put a PEM certificate (with any intermediates) as `cert.pem` and its unencrypted PEM private key as `key.pem` into a `tls` folder of the data mount, i.e. `disk1/mikroarm5-data/tls/` on the router (upload with WinBox/WebFig Files or `scp`), then restart the container. The log shows `"source":"provided"`. The app only reads these files: it never overwrites, renews or deletes them. If the certificate expires or one of the files is deleted, the app logs a warning and falls back to an in-memory self-signed certificate on its next start; replace the files and restart to switch back. Unparseable or mismatched files stop the container with `cannot set up https`.
- The session cookie gets the `Secure` flag with HTTPS on. HSTS is not sent, so setting `DASHBOARD_HTTPS=false` again returns to plain HTTP without browser trouble.

## 6. Upload and create the container

Upload the tar: Winbox "Files" (drag and drop), or from your computer:

```
scp dist/mikroarm5-dashboards-armv5.tar admin@192.168.88.1:/mikroarm5-dashboards-armv5.tar
```

(use `disk1/...` as the destination if you want it on the USB disk). Then:

```
/container/add file=mikroarm5-dashboards-armv5.tar name=dashboards interface=veth-dash root-dir=disk1/containers/dashboards mountlists=MOUNT_DASH envlists=ENV_DASH hostname=dashboards logging=yes start-on-boot=yes
/container/print
```

Wait until `status` changes from `extracting` to `stopped`, then start it:

```
/container/start dashboards
```

#### Publishing to a registry (instead of uploading the tar)

With the image pushed by `scripts/publish.sh` (step 1), point the router at the registry and add the container with `remote-image` instead of `file`. `tmpdir` is where the download is unpacked; put it on the USB disk:

```
/container/config/set registry-url=https://registry-1.docker.io tmpdir=disk1/tmp
/container/add remote-image=<user>/mikroarm5-dashboards:latest name=dashboards interface=veth-dash root-dir=disk1/containers/dashboards mountlists=MOUNT_DASH envlists=ENV_DASH hostname=dashboards logging=yes start-on-boot=yes
```

Docker Hub is the default when `registry-url` is empty. For another registry set `registry-url` to its address, and for a private repository also set `username` and `password` in `/container/config`. Then wait for `stopped` and start the container as above.

If `/container/add` complains about unknown parameters, run `/container/add ?` (or tab-complete) on your router; RouterOS 7.2x moved to list-based `mountlists=`/`envlists=` and older docs show `mounts=`/`envlist=`.

## 7. Verify

```
/container/print
/log/print where topics~"container"
```

Logs are JSON; a healthy start shows `"msg":"starting"` and no errors. Then open `http://192.168.88.1:8080` (or `http://172.17.0.2:8080`; `https://` with `DASHBOARD_HTTPS=true`), log in with the dashboard credentials. The status pill should be live, not "stale". Reference screenshot: `docs/proof/screenshots/real/home.png`. Check from the router:

```
/tool/fetch url="http://172.17.0.2:8080/healthz" output=user
# with DASHBOARD_HTTPS=true (self-signed certificate):
/tool/fetch url="https://172.17.0.2:8080/healthz" check-certificate=no output=user
```

## 8. Upgrade

State (settings, 30-day totals, the System page and Network page histories) lives in the mount, so it survives:

```
/container/stop dashboards
/container/remove dashboards
/file/remove mikroarm5-dashboards-armv5.tar
```

Upload the new tar (or publish a new image and use `remote-image=` again; there is no `/file/remove` then), then repeat the `/container/add ...` and `/container/start` from step 6 with the same mount and env lists. (The app saves `state.json` on stop.) Optionally clean the old `root-dir` if it is not removed automatically.

## 9. Troubleshooting

| Symptom | Check |
|---|---|
| `/container/add file=...` fails or the image never reaches `stopped` | Check free space (`/system/resource/print`, `/disk/print`). Re-upload the file and make sure the full size transferred. Try the fallback `mikroarm5-dashboards-armv5-oci.tar`. Confirm the container package is installed and device-mode `container=yes` is active. |
| "not enough space" or extraction is slow | Use a USB disk for `root-dir`; remove old tars and unused containers. |
| Container stuck/stops immediately | `/log/print where topics~"container"`. A missing required env var prints `invalid configuration` and exits 1. |
| Dashboard loads but the "stale" pill shows | The REST call fails; `lastError` in `/api/dashboard` says why. `401`/`403`: wrong `ROUTER_USER`/`ROUTER_PASSWORD`, group lacks `read,api,rest-api`, or the user's `address` does not include `172.17.0.2`. Timeout/refused: `www` disabled, wrong `ROUTER_ADDRESS`/port, `available-from` not covering `172.17.0.0/24`, firewall input rule missing. `403 Forbidden` page: REST disabled for plain HTTP in `/ip/service/webserver`. |
| Cannot reach the dashboard from the LAN | dst-nat and forward accept rules, rule order, `/ip/firewall/connection/print`, container running (`/container/print`). |
| 30-day totals roll over at the wrong hour | `TZ` not set (defaults to UTC). |
| Clients page empty or a device missing | `error` in `/api/clients` says why if a table cannot be read (check the user group as for the stale pill). A device is listed only if it has an IPv4 address and the router sees it: a bridge host entry, a Wi-Fi registration, or a live ARP entry plus a DHCP lease. Devices with a static IP and no traffic, or only on IPv6, can be missing. Clients behind a standalone AP show up as wired until the AP's port is added under Settings, "Wireless Access Point interfaces". |
| Client traffic looks too low | Traffic between two clients in the same bridge/VLAN is switched in hardware and never seen by connection tracking, so it is not counted; only traffic routed by the router (internet, inter-VLAN) is. |
| Network graphs show an unexpected set of interfaces or none | The set follows `/tool/graphing/interface` (enabled rules; `all` or no enabled rule means every non-loopback interface, max 16). Changes apply within about a minute. If the rules cannot be read, the app logs a warning once and keeps the last selection. Graphs fill only from app start; polls more than 10 minutes apart leave a gap. Disabling or removing a Graphing rule drops that interface's stored history at once (as RouterOS does); with `all`/no rule, an interface that disappears keeps its history until it ages out. |
| WAN section missing | Set the WAN interface names in Settings; the section is hidden when the list is empty. Unknown names are flagged in Settings. |
| WAN status shows Unknown, or the outage count looks off | Unknown: the name is not on the router (`/interface/print`). `outages` is counted since the app started tracking the interface (seeded from the router's `link-downs`) and includes router reboots; the router's own counter resets on reboot, the app's does not. If routes or DHCP clients cannot be read (warning in the log), only the link is checked. |
| Browser shows "not secure" / certificate warning | Expected with `DASHBOARD_HTTPS=true` and no own certificate: the in-memory self-signed certificate is new after every restart. Verify the fingerprint against the `https certificate` log line, or provide your own `cert.pem`/`key.pem` in `tls/` of the data mount. |
| `400 Client sent an HTTP request to an HTTPS server` / `ERR_SSL_PROTOCOL_ERROR` | Scheme mismatch: use `https://` when `DASHBOARD_HTTPS=true`, `http://` otherwise. |
| Container exits with `cannot set up https` | `cert.pem`/`key.pem` in `tls/` of the data mount cannot be parsed or do not belong together. Fix or remove them. |
| Settings/history lost after upgrade | The mount was not reused or `DATA_DIR` was changed; the state file is `/data/state.json`. |

## Sources (MikroTik documentation, checked 2026-12-11; registry pull checked 2026-12-21)

- Container guide: https://manual.mikrotik.com/docs/containers/ (also https://help.mikrotik.com/docs/spaces/ROS/pages/84901929/Container, which now redirects to manual.mikrotik.com)
- `/container` CLI reference: https://manual.mikrotik.com/docs/cli-reference/container/
- REST API: https://manual.mikrotik.com/docs/developer-guides/rest-api/
- `/ip/service` reference: https://manual.mikrotik.com/docs/cli-reference/ip/service/
- `/user/group` reference: https://manual.mikrotik.com/docs/cli-reference/user/group/

Items not found in those pages and taken from general RouterOS knowledge (verify on the router with `?` / tab completion): the firewall filter rule examples, the `/tool/fetch` check, and `/disk/print`.
