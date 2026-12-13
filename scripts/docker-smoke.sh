#!/usr/bin/env bash
# Docker smoke test: builds the armv5 image and exercises it against fakerouteros under QEMU.
set -euo pipefail
cd "$(dirname "$0")/.."

IMG=mikroarm5-dashboards:smoke
FAKE_IMG=mikroarm5-fakerouteros:smoke
NET=mikroarm5-smoke-net
APP=mikroarm5-smoke-app
FAKE=mikroarm5-smoke-fake
PORT=${SMOKE_PORT:-18099}
PROOF=docs/proof/api
TMP=$(mktemp -d)
mkdir -p "$PROOF"
: > "$PROOF/smoke.log"
exec > >(tee -a "$PROOF/smoke.log") 2>&1

cleanup() {
  docker rm -f "$APP" "$FAKE" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
  rm -rf "$TMP" 2>/dev/null || docker run --rm -v "$TMP:/d" busybox rm -rf /d/state.json 2>/dev/null || true
}
trap cleanup EXIT
cleanup >/dev/null 2>&1 || true
TMP=$(mktemp -d)

pass() { echo "PASS: $*"; }
fail() { echo "FAIL: $*"; exit 1; }
pretty() { python3 -m json.tool 2>/dev/null || cat; }

echo "== build images"
docker buildx build --platform linux/arm/v5 --load --build-arg VERSION=smoke -t "$IMG" .
docker buildx build --platform "linux/$(docker version -f '{{.Server.Arch}}')" --target fakerouteros --load -t "$FAKE_IMG" .

echo "== image checks"
docker image inspect "$IMG" > "$PROOF/image-inspect.txt"
arch=$(docker image inspect -f '{{.Architecture}}' "$IMG")
variant=$(docker image inspect -f '{{.Variant}}' "$IMG")
[ "$arch" = arm ] && [ "$variant" = v5 ] || fail "arch=$arch variant=$variant"
pass "architecture arm/$variant"
size=$(docker image inspect -f '{{.Size}}' "$IMG")
echo "image size: $size bytes"
[ "$size" -lt 15000000 ] || fail "image size $size >= 15MB"
pass "image size < 15MB"

echo "== start containers"
docker network create "$NET" >/dev/null
docker run -d --name "$FAKE" --network "$NET" "$FAKE_IMG" -listen :18080 -user smokerouter -pass smokerouter-pw >/dev/null
run_app() {
  docker run -d --name "$APP" --platform linux/arm/v5 --network "$NET" -p "127.0.0.1:$PORT:8080" \
    -v "$TMP:/data" -e PERSIST_INTERVAL=20s -e POLL_INTERVAL=2s \
    -e DASHBOARD_USER=admin -e DASHBOARD_PASSWORD=admin-smoke \
    -e ROUTER_USER=smokerouter -e ROUTER_PASSWORD=smokerouter-pw \
    -e ROUTER_ADDRESS="$FAKE:18080" -e ROUTER_SCHEME=http "$IMG" >/dev/null
}
run_app
BASE="http://127.0.0.1:$PORT"

for i in $(seq 1 30); do
  code=$(curl -s -o "$PROOF/healthz.txt" -w '%{http_code}' "$BASE/healthz" || true)
  [ "$code" = 200 ] && break; sleep 1
done
[ "$code" = 200 ] || { docker logs "$APP" || true; fail "/healthz returned $code"; }
pass "/healthz 200"

JAR="$TMP.cookies"
code=$(curl -s -o /dev/null -w '%{http_code}' -c "$JAR" --data-urlencode username=admin --data-urlencode password=admin-smoke "$BASE/login")
[ "$code" = 303 ] || fail "login returned $code"
grep -q session "$JAR" || fail "no session cookie"
pass "login 303 + session cookie"

sleep 6
curl -sf -b "$JAR" "$BASE/api/dashboard" > "$TMP/dash.json" || fail "dashboard request"
python3 -m json.tool < "$TMP/dash.json" > "$PROOF/dashboard.json"
grep -q '"stale": *false' "$PROOF/dashboard.json" || { cat "$PROOF/dashboard.json"; fail "dashboard stale"; }
python3 - "$TMP/dash.json" <<'PY' || fail "totalRxBps not > 0"
import json,sys
d=json.load(open(sys.argv[1])); sys.exit(0 if d.get("totalRxBps",0)>0 else 1)
PY
pass "dashboard stale=false, totalRxBps>0"

curl -sf -b "$JAR" "$BASE/api/interfaces" | pretty > "$PROOF/interfaces.json" || fail "interfaces"
pass "/api/interfaces ok"

code=$(curl -s -o /dev/null -w '%{http_code}' -b "$JAR" -H 'Content-Type: application/json' -d '{"wanInterfaces":"wan_eth1"}' "$BASE/api/settings")
[ "$code" = 200 ] || fail "POST settings $code"
pass "POST /api/settings 200"
sleep 4
curl -sf -b "$JAR" "$BASE/api/dashboard" > "$TMP/dash2.json"
python3 - "$TMP/dash2.json" <<'PY' || fail "wan is null after settings"
import json,sys
d=json.load(open(sys.argv[1])); sys.exit(0 if d.get("wan") is not None else 1)
PY
pass "dashboard wan non-null"
curl -sf -b "$JAR" "$BASE/api/settings" | pretty > "$PROOF/settings.json"

echo "== clients"
code=$(curl -s -o /dev/null -w '%{http_code}' -b "$JAR" -H 'Content-Type: application/json' -d '{"wirelessInterfaces":"ether3_ap"}' "$BASE/api/settings")
[ "$code" = 200 ] || fail "POST wireless settings $code"
pass "POST /api/settings wirelessInterfaces 200"
sleep 5
curl -sf -b "$JAR" "$BASE/api/clients" > "$TMP/clients.json" || fail "clients request"
python3 -m json.tool < "$TMP/clients.json" > "$PROOF/clients.json"
python3 - "$TMP/clients.json" <<'PY2' || { cat "$PROOF/clients.json"; fail "clients checks"; }
import json,sys
d=json.load(open(sys.argv[1]))
ok=len(d.get("wired") or [])>0 and len(d.get("wireless") or [])>0 and d.get("stale") is False
ok=ok and any(c.get("rxBps",0)>0 for c in (d.get("wired") or [])+(d.get("wireless") or []))
sys.exit(0 if ok else 1)
PY2
pass "/api/clients wired>0, wireless>0, stale=false, some rxBps>0"
curl -sf -b "$JAR" "$BASE/api/dashboard" > "$TMP/dash3.json"
python3 - "$TMP/dash3.json" "$TMP/clients.json" <<'PY2' || fail "dashboard client counts mismatch"
import json,sys
d=json.load(open(sys.argv[1])); c=json.load(open(sys.argv[2]))
n=d.get("clients") or {}
sys.exit(0 if n.get("wired")==len(c["wired"]) and n.get("wireless")==len(c["wireless"]) else 1)
PY2
pass "dashboard clients counts match /api/clients"

echo "== system history"
curl -sf -b "$JAR" "$BASE/api/system/history" > "$TMP/hist.json" || fail "system history request"
python3 -m json.tool < "$TMP/hist.json" > "$PROOF/system-history.json"
python3 - "$TMP/hist.json" <<'PY3' || { cat "$PROOF/system-history.json"; fail "system history checks"; }
import json,sys
d=json.load(open(sys.argv[1]))
ok=d["daily"]["step"]==300 and d["weekly"]["step"]==1800 and d["monthly"]["step"]==7200
ok=ok and d.get("memTotal",0)>0 and d.get("diskTotal",0)>0 and len(d["daily"]["points"])>=1
sys.exit(0 if ok else 1)
PY3
pass "/api/system/history steps 300/1800/7200, memTotal>0, diskTotal>0, daily points>=1"
code=$(curl -s -o "$TMP/system.html" -w '%{http_code}' -b "$JAR" "$BASE/system")
[ "$code" = 200 ] || fail "/system returned $code"
grep -q hist-mem-weekly "$TMP/system.html" || fail "/system has no hist-mem-weekly"
pass "/system 200 with hist-mem-weekly"

echo "== network history"
curl -sf -b "$JAR" "$BASE/api/network/history" > "$TMP/net.json" || fail "network history request"
python3 -m json.tool < "$TMP/net.json" > "$PROOF/network-history.json"
python3 - "$TMP/net.json" <<'PY4' || { cat "$PROOF/network-history.json"; fail "network history checks"; }
import json,sys
d=json.load(open(sys.argv[1]))
want=["lan_bridge","lte1","vlan10","vlan20","wan_eth1"]
ok=d["daily"]["step"]==300 and d["monthly"]["step"]==7200 and d["stale"] is False
ok=ok and [s["name"] for s in d["daily"]["series"]]==want and [s["name"] for s in d["monthly"]["series"]]==want
wan=[s for s in d["daily"]["series"] if s["name"]=="wan_eth1"][0]["points"]
ok=ok and len(wan)>=1 and wan[-1]["in"]>0 and wan[-1]["out"]>0
sys.exit(0 if ok else 1)
PY4
pass "/api/network/history steps 300/7200, series = graphing rules, wan_eth1 in/out > 0"
code=$(curl -s -o "$TMP/network.html" -w '%{http_code}' -b "$JAR" "$BASE/network")
[ "$code" = 200 ] || fail "/network returned $code"
grep -q 'id="net-daily"' "$TMP/network.html" && grep -q 'id="net-monthly"' "$TMP/network.html" || fail "/network has no traffic graphs"
pass "/network 200 with net-daily and net-monthly"

for i in $(seq 1 30); do [ -f "$TMP/state.json" ] && break; sleep 1; done
[ -f "$TMP/state.json" ] || fail "state.json not created"
pass "state.json persisted"
for i in $(seq 1 60); do grep -q resourceHistory "$TMP/state.json" 2>/dev/null && break; sleep 1; done
grep -q resourceHistory "$TMP/state.json" || fail "state.json has no resourceHistory"
pass "state.json contains resourceHistory"
for i in $(seq 1 60); do grep -q trafficHistory "$TMP/state.json" 2>/dev/null && break; sleep 1; done
grep -q trafficHistory "$TMP/state.json" || fail "state.json has no trafficHistory"
pass "state.json contains trafficHistory"
wan_t() { python3 -c 'import json,sys; d=json.load(sys.stdin); print([s for s in d["daily"]["series"] if s["name"]=="wan_eth1"][0]["points"][0]["t"])'; }
net_t0=$(curl -sf -b "$JAR" "$BASE/api/network/history" | wan_t) || fail "network history before restart"
first_t() { python3 -c 'import json,sys; print(json.load(sys.stdin)["daily"]["points"][0]["t"])'; }
hist_t0=$(curl -sf -b "$JAR" "$BASE/api/system/history" | first_t) || fail "history before restart"

echo "== restart"
docker restart "$APP" >/dev/null
for i in $(seq 1 30); do curl -sf "$BASE/healthz" >/dev/null 2>&1 && break; sleep 1; done
code=$(curl -s -o /dev/null -w '%{http_code}' -c "$JAR" --data-urlencode username=admin --data-urlencode password=admin-smoke "$BASE/login")
[ "$code" = 303 ] || fail "login after restart $code"
curl -sf -b "$JAR" "$BASE/api/settings" | pretty > "$PROOF/settings-after-restart.json"
grep -q wan_eth1 "$PROOF/settings-after-restart.json" || fail "settings lost after restart"
pass "settings survive restart"
grep -q ether3_ap "$PROOF/settings-after-restart.json" || fail "wirelessInterfaces lost after restart"
pass "wirelessInterfaces survive restart"
hist_t1=$(curl -sf -b "$JAR" "$BASE/api/system/history" | first_t) || fail "history after restart"
echo "daily.points[0].t before=$hist_t0 after=$hist_t1"
[ "$hist_t0" = "$hist_t1" ] || fail "resource history lost after restart"
pass "resource history survives restart"
net_t1=$(curl -sf -b "$JAR" "$BASE/api/network/history" | wan_t) || fail "network history after restart"
echo "wan_eth1 daily points[0].t before=$net_t0 after=$net_t1"
[ "$net_t0" = "$net_t1" ] || fail "traffic history lost after restart"
pass "traffic history survives restart"
for i in $(seq 1 30); do grep -q clientDaily "$TMP/state.json" 2>/dev/null && break; sleep 1; done
grep -q clientDaily "$TMP/state.json" || fail "state.json has no clientDaily"
pass "state.json contains clientDaily"

echo "== graceful stop"
start=$(date +%s)
docker stop -t 10 "$APP" >/dev/null
elapsed=$(( $(date +%s) - start ))
code=$(docker inspect -f '{{.State.ExitCode}}' "$APP")
echo "stop took ${elapsed}s, exit code $code"
[ "$elapsed" -lt 10 ] || fail "stop took ${elapsed}s"
[ "$code" != 137 ] || fail "container was killed"
docker logs "$APP" 2>&1 | tail -5
docker logs "$APP" 2>&1 | grep -qi shut || fail "no shutdown message in logs"
pass "graceful shutdown"

echo "ALL SMOKE CHECKS PASSED"
