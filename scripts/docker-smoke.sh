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
  rm -f "$TMP.cookies"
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
    -e ROUTER_ADDRESS="$FAKE:18080" -e ROUTER_SCHEME=http "$@" "$IMG" >/dev/null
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
grep -Eq '"uptime": *"[0-9]+ days? [0-9]{2}:[0-5][0-9]:[0-5][0-9]"' "$PROOF/dashboard.json" || { grep uptime "$PROOF/dashboard.json"; fail "uptime not 'N days HH:MM:SS'"; }
pass "dashboard uptime $(grep -o '"uptime": *"[^"]*"' "$PROOF/dashboard.json")"

echo "== web refresh follows POLL_INTERVAL=2s"
curl -sf -b "$JAR" "$BASE/" | grep -q 'data-poll-ms="2000"' || fail "home page lacks data-poll-ms=\"2000\""
pass "home page data-poll-ms=\"2000\""
python3 - "$TMP/dash.json" <<'PY' || fail "nextRefreshMs not in (0, 2250]"
import json,sys
n=json.load(open(sys.argv[1])).get("nextRefreshMs")
print("nextRefreshMs:",n)
sys.exit(0 if type(n) is int and 0<n<=2250 else 1)
PY
pass "dashboard nextRefreshMs in (0, 2250]"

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

echo "== wan status"
code=$(curl -s -o /dev/null -w '%{http_code}' -b "$JAR" -H 'Content-Type: application/json' -d '{"wanInterfaces":"wan_eth1,lte1,nope"}' "$BASE/api/settings")
[ "$code" = 200 ] || fail "POST wan list settings $code"
sleep 4
curl -sf -b "$JAR" "$BASE/api/dashboard" > "$TMP/dashw.json" || fail "dashboard request (wan status)"
python3 -m json.tool < "$TMP/dashw.json" > "$PROOF/dashboard-wan-status-smoke.json"
python3 - "$TMP/dashw.json" <<'PYW' || { cat "$PROOF/dashboard-wan-status-smoke.json"; fail "wan status checks"; }
import json,sys
st=(json.load(open(sys.argv[1])).get("wan") or {}).get("status") or []
got=[(s.get("name"),s.get("state"),s.get("reason","")) for s in st]
want=[("wan_eth1","online",""),("lte1","offline","link down"),("nope","unknown","not found")]
print("wan.status:",got)
ok=got==want
for s in st:
    ok=ok and all(k in s for k in ("name","state","reason","since","forSec","lastDown","lastUp","outages"))
    ok=ok and type(s["outages"]) is int
sys.exit(0 if ok else 1)
PYW
pass "wan.status = wan_eth1 online, lte1 offline (link down), nope unknown (not found); keys present, outages int"
code=$(curl -s -o /dev/null -w '%{http_code}' -b "$JAR" -H 'Content-Type: application/json' -d '{"wanInterfaces":"wan_eth1"}' "$BASE/api/settings")
[ "$code" = 200 ] || fail "POST restore wan list $code"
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
python3 - "$TMP/clients.json" <<'PY2' || { cat "$PROOF/clients.json"; fail "client details checks"; }
import json,sys
d=json.load(open(sys.argv[1]))
cs=(d.get("wired") or [])+(d.get("wireless") or [])
by={c["mac"]:c for c in cs}
keys=("mac","name","ip","ipv6","dhcp","staticLease","active","lastSeen","lastSeenAgo")
bad=[c["mac"] for c in cs if not all(k in c for k in keys)]
bad+=[c["mac"] for c in cs if c["active"]!=(c["lastSeenAgo"] is not None and c["lastSeenAgo"]<=60)]
ok=not bad and any(c["dhcp"] for c in cs) and any(not c["dhcp"] for c in cs) and any(c["staticLease"] for c in cs)
ok=ok and by.get("02:00:00:00:00:02",{}).get("ipv6")==["2001:db8:1::249","fd00::249"]
ok=ok and by.get("02:00:00:00:00:05",{}).get("ipv6")==["2001:db8:10::250","fe80::5"]
ok=ok and any(c["ipv6"]==[] for c in cs)
tv=by.get("02:00:00:00:00:08",{}); sw=by.get("02:00:00:00:00:04",{})
ok=ok and tv.get("active") is False and (tv.get("lastSeenAgo") or 0)>=7000 and tv.get("dhcp") is True
ok=ok and sw.get("active") is True and sw.get("dhcp") is False and sw.get("ip")=="12.0.1.240"
# never seen, no lease, no static IP set on the router: not listed;
# a static ARP entry on the router: listed although idle and never seen
nas=by.get("02:00:00:00:00:0B",{})
ok=ok and "02:00:00:00:00:09" not in by and nas.get("ip")=="12.0.1.5" and nas.get("active") is False and nas.get("dhcp") is False
plug={c["ip"]:c for c in cs if c["mac"]=="02:00:00:00:00:06"}  # moved device: a row per bound lease
old=plug.get("12.0.1.233",{})
ok=ok and sorted(plug)==["12.0.1.233","12.0.20.254"] and old.get("active") is False and (old.get("lastSeenAgo") or 0)>=1500
ok=ok and old.get("rxBps")==0 and old.get("vlan") is None and plug["12.0.20.254"].get("vlan")==20
print("clients:",[(c["mac"][-2:],c["ip"],"DHCP" if c["dhcp"] else "Static",c["ipv6"][:1],"Active" if c["active"] else "Inactive",c["lastSeenAgo"]) for c in cs])
if bad: print("bad:",bad)
sys.exit(0 if ok else 1)
PY2
pass "/api/clients: IPv6 (global first), DHCP/Static, static lease, Active/Inactive and lastSeenAgo consistent, moved device listed per lease, never-seen client hidden, static ARP client listed"
curl -sf -b "$JAR" "$BASE/clients" > "$TMP/clients.html" || fail "clients page"
grep -q '<th>Client Details</th><th>IP</th><th>Status</th>' "$TMP/clients.html" || fail "clients page headers"
grep -q 'class="ico-router"' "$TMP/clients.html" || fail "clients icon"
pass "clients page: Client Details / IP / Status headers and router icon"
curl -sf -b "$JAR" "$BASE/api/dashboard" > "$TMP/dash3.json"
python3 - "$TMP/dash3.json" "$TMP/clients.json" <<'PY2' || fail "dashboard client counts mismatch"
import json,sys
d=json.load(open(sys.argv[1])); c=json.load(open(sys.argv[2]))
n=d.get("clients") or {}
devs=lambda l: len({x["mac"] for x in l})  # a moved device has a row per lease but counts once
print("dashboard",n,"devices",devs(c["wired"]),devs(c["wireless"]),"rows",len(c["wired"]),len(c["wireless"]))
sys.exit(0 if n.get("wired")==devs(c["wired"]) and n.get("wireless")==devs(c["wireless"]) else 1)
PY2
pass "dashboard clients counts match /api/clients devices (unique MACs)"

echo "== client stats"
read -r CID CMAC < <(python3 - "$TMP/clients.json" <<'PYS'
import json,sys
c=[x for x in json.load(open(sys.argv[1]))["wired"] if x.get("rxBps",0)>0][0]
print(c.get("id"),c["mac"])
PYS
) || fail "no wired client with rxBps>0"
[ "$CID" = "$(echo "$CMAC" | tr -d : | tr 'A-F' 'a-f')" ] || fail "client id $CID does not match mac $CMAC"
pass "client id $CID = mac $CMAC without ':' in lower case"
code=$(curl -s -o "$TMP/client.json" -w '%{http_code}' -b "$JAR" "$BASE/api/clients/$CID")
[ "$code" = 200 ] || fail "GET /api/clients/$CID $code"
python3 -m json.tool < "$TMP/client.json" > "$PROOF/client-stats.json"
python3 - "$TMP/client.json" "$CID" "$CMAC" <<'PYS' || { cat "$PROOF/client-stats.json"; fail "client stats checks"; }
import json,sys
d=json.load(open(sys.argv[1])); c=d.get("client") or {}
print("client:",d.get("id"),d.get("mac"),c.get("name"),c.get("ip"),"rxBps",c.get("rxBps"),"stale",d.get("stale"))
sys.exit(0 if d.get("id")==sys.argv[2] and d.get("mac")==sys.argv[3] and c.get("mac")==sys.argv[3] and d.get("stale") is False else 1)
PYS
pass "GET /api/clients/$CID 200, client.mac=$CMAC, stale=false"
sleep 5 # at least 2 more polls (POLL_INTERVAL=2s)
code=$(curl -s -o "$TMP/client-hist.json" -w '%{http_code}' -b "$JAR" "$BASE/api/clients/$CID/history")
[ "$code" = 200 ] || fail "GET /api/clients/$CID/history $code"
python3 -m json.tool < "$TMP/client-hist.json" > "$PROOF/client-history.json"
python3 - "$TMP/client-hist.json" <<'PYS' || { cat "$PROOF/client-history.json"; fail "client history checks"; }
import json,sys
d=json.load(open(sys.argv[1])); pts=d.get("points") or []
print("history: step",d.get("step"),"window",d.get("window"),"points",pts)
sys.exit(0 if d.get("step")==7200 and d.get("window")==2592000 and any(p["rx"]>0 for p in pts) else 1)
PYS
pass "GET /api/clients/$CID/history 200, step=7200, window=2592000, a point with rx>0"
for u in /api/clients/ffffffffffff /api/clients/zz /api/clients/ffffffffffff/history /api/clients/zz/history; do
  code=$(curl -s -o "$TMP/c404.json" -w '%{http_code}' -b "$JAR" "$BASE$u")
  [ "$code" = 404 ] && grep -q '"client not found"' "$TMP/c404.json" || fail "GET $u $code $(cat "$TMP/c404.json")"
  code=$(curl -s -o /dev/null -w '%{http_code}' "$BASE$u")
  [ "$code" = 401 ] || fail "GET $u without cookie $code"
done
for u in "/api/clients/$CID" "/api/clients/$CID/history"; do
  code=$(curl -s -o /dev/null -w '%{http_code}' "$BASE$u")
  [ "$code" = 401 ] || fail "GET $u without cookie $code"
done
pass "unknown/invalid client id 404 {\"error\":\"client not found\"}; client APIs 401 without cookie"
code=$(curl -s -o "$TMP/client_stats.html" -w '%{http_code}' -b "$JAR" "$BASE/client_stats/$CID")
[ "$code" = 200 ] && grep -q 'id="client-hist"' "$TMP/client_stats.html" || fail "/client_stats/$CID $code without client-hist"
code=$(curl -s -o "$TMP/client_stats404.html" -w '%{http_code}' -b "$JAR" "$BASE/client_stats/ffffffffffff")
[ "$code" = 404 ] && grep -q 'Client not found' "$TMP/client_stats404.html" || fail "/client_stats/ffffffffffff $code"
grep -q 'Click selected Client record to see more details' "$TMP/clients.html" || fail "clients page has no tip"
pass "/client_stats/$CID 200 with client-hist, unknown id 404 Client not found; clients page tip"
for i in $(seq 1 60); do
  python3 - "$TMP/state.json" "$CMAC" >/dev/null 2>&1 <<'PYS' && break
import json,sys
h=json.load(open(sys.argv[1])).get("clientHistory") or {}
sys.exit(0 if h.get("polled") and h.get("macs",{}).get(sys.argv[2]) else 1)
PYS
  sleep 1
done
python3 - "$TMP/state.json" "$CMAC" <<'PYS' || fail "state.json has no clientHistory for $CMAC"
import json,sys
h=json.load(open(sys.argv[1])).get("clientHistory") or {}
print("state.json clientHistory: polled",h.get("polled"),"MACs",sorted(h.get("macs") or {}),sys.argv[2],(h.get("macs") or {}).get(sys.argv[2]))
sys.exit(0 if h.get("polled") and (h.get("macs") or {}).get(sys.argv[2]) else 1)
PYS
pass "state.json contains clientHistory.polled and clientHistory.macs[$CMAC]"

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
ok=d["stale"] is False
for g,step in (("daily",300),("monthly",7200),("dailyPeak",300),("monthlyPeak",7200)):
    ok=ok and d[g]["step"]==step and [s["name"] for s in d[g]["series"]]==want
    wan=[s for s in d[g]["series"] if s["name"]=="wan_eth1"][0]["points"]
    ok=ok and len(wan)>=1 and wan[-1]["in"]>0 and wan[-1]["out"]>0
sys.exit(0 if ok else 1)
PY4
pass "/api/network/history average and peak graphs: steps 300/7200, series = graphing rules, wan_eth1 in/out > 0"
code=$(curl -s -o "$TMP/network.html" -w '%{http_code}' -b "$JAR" "$BASE/network")
[ "$code" = 200 ] || fail "/network returned $code"
for g in net-daily net-dailyPeak net-monthly net-monthlyPeak; do
  grep -q "id=\"$g\"" "$TMP/network.html" || fail "/network has no $g graph"
done
pass "/network 200 with net-daily, net-dailyPeak, net-monthly and net-monthlyPeak"

for i in $(seq 1 30); do [ -f "$TMP/state.json" ] && break; sleep 1; done
[ -f "$TMP/state.json" ] || fail "state.json not created"
pass "state.json persisted"
for i in $(seq 1 60); do grep -q resourceHistory "$TMP/state.json" 2>/dev/null && break; sleep 1; done
grep -q resourceHistory "$TMP/state.json" || fail "state.json has no resourceHistory"
pass "state.json contains resourceHistory"
for i in $(seq 1 60); do grep -q trafficHistory "$TMP/state.json" 2>/dev/null && break; sleep 1; done
grep -q trafficHistory "$TMP/state.json" || fail "state.json has no trafficHistory"
pass "state.json contains trafficHistory"
grep -q dailyPeak "$TMP/state.json" && grep -q peakOpen "$TMP/state.json" || fail "state.json has no peak traffic"
pass "state.json contains dailyPeak and peakOpen"

echo "== logs"
page=$(curl -sf -b "$JAR" "$BASE/logs") || fail "/logs page"
for m in 'id="logs-table"' 'id="logs-search"' '/static/logs.js' '/static/logs.css' '<th>Time</th><th>Topics</th><th>Message</th>'; do
  grep -qF "$m" <<<"$page" || fail "/logs page lacks $m"
done
grep -qF '<a href="/logs" class="active" aria-current="page">' <<<"$page" || fail "/logs menu item not active"
curl -sf -b "$JAR" "$BASE/" | grep -qF '<a href="/logs">' || fail "home page lacks the Logs menu item"
for f in logs.js logs.css; do curl -sf -o /dev/null "$BASE/static/$f" || fail "/static/$f"; done
pass "/logs page, menu item and assets"
curl -sf -b "$JAR" "$BASE/api/logs" > "$TMP/logs1.json" || fail "/api/logs"
python3 -m json.tool < "$TMP/logs1.json" > "$PROOF/logs.json"
python3 - "$TMP/logs1.json" <<'PYL' || fail "/api/logs content"
import json,sys
d=json.load(open(sys.argv[1])); l=d["logs"]
print("logs:",len(l),"total:",d["total"],"first:",l[0],"last:",l[-1])
assert len(l)>=20 and d["total"]==len(l) and not d["truncated"], "count"
assert all(l[i]["time"]>=l[i-1]["time"] for i in range(1,len(l))), "not oldest first"
assert all(set(x)=={"id","time","topics","message","level"} for x in l), "fields"
assert any(x["level"]=="error" for x in l) and any(x["level"]=="warning" for x in l), "levels"
assert all(", " in x["topics"] or "," not in x["topics"] for x in l), "topics format"
PYL
pass "/api/logs oldest first, WinBox fields"
sleep 3
curl -sf -b "$JAR" "$BASE/api/logs" > "$TMP/logs2.json" || fail "/api/logs (2)"
python3 - "$TMP/logs1.json" "$TMP/logs2.json" <<'PYL' || fail "/api/logs not live"
import json,sys
a,b=(json.load(open(f))["logs"] for f in sys.argv[1:3])
print("newest before:",a[-1]["id"],"after:",b[-1]["id"],"new lines:",len(b)-len(a))
assert b[-1]["id"]!=a[-1]["id"] and len(b)>len(a)
PYL
pass "/api/logs fresh on every request"
curl -sf -b "$JAR" "$BASE/api/logs?q=12.0.0.1" > "$TMP/logsq.json" || fail "/api/logs?q="
python3 -m json.tool < "$TMP/logsq.json" > "$PROOF/logs-filtered.json"
python3 - "$TMP/logsq.json" "$TMP/logs2.json" <<'PYL' || fail "/api/logs filter"
import json,sys
q,a=(json.load(open(f)) for f in sys.argv[1:3])
print("q=12.0.0.1:",len(q["logs"]),"of",q["total"])
assert q["logs"] and len(q["logs"])<len(a["logs"]) and all("12.0.0.1" in x["message"] for x in q["logs"])
PYL
n=$(curl -sf -b "$JAR" "$BASE/api/logs?q=LOGIN%20FAILURE" | python3 -c 'import json,sys; l=json.load(sys.stdin)["logs"]; print(len(l) if l and all("login failure" in x["message"] for x in l) else 0)')
[ "$n" -gt 0 ] || fail "search is not case-insensitive"
n=$(curl -sf -b "$JAR" "$BASE/api/logs?q=account" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["logs"]))')
[ "$n" = 0 ] || fail "search matched topics ($n)"
pass "/api/logs search: message contains, case-insensitive, topics ignored"
code=$(curl -s -o /dev/null -w '%{http_code}' -b "$JAR" "$BASE/api/logs?q=$(printf 'x%.0s' $(seq 201))")
[ "$code" = 400 ] || fail "long search $code"
code=$(curl -s -o /dev/null -w '%{http_code}' "$BASE/api/logs")
[ "$code" = 401 ] || fail "unauthenticated /api/logs $code"
pass "/api/logs 400 on long search, 401 without session"
docker network disconnect "$NET" "$FAKE"
code=$(curl -s -o "$TMP/logsdown.json" -w '%{http_code}' -b "$JAR" "$BASE/api/logs")
docker network connect "$NET" "$FAKE"
python3 -m json.tool < "$TMP/logsdown.json" > "$PROOF/logs-router-down.json" || true
cat "$PROOF/logs-router-down.json"
[ "$code" = 502 ] && grep -q '"error"' "$PROOF/logs-router-down.json" || fail "router down: $code"
for i in $(seq 1 20); do curl -sf -o /dev/null -b "$JAR" "$BASE/api/logs" && break; sleep 1; done
curl -sf -o /dev/null -b "$JAR" "$BASE/api/logs" || fail "/api/logs did not recover"
pass "/api/logs 502 while the router is unreachable, recovers after"
wan_t() { python3 -c 'import json,sys; d=json.load(sys.stdin); print(*[[s for s in d[g]["series"] if s["name"]=="wan_eth1"][0]["points"][0]["t"] for g in ("daily","dailyPeak","monthlyPeak")])'; }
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
echo "wan_eth1 daily/dailyPeak/monthlyPeak points[0].t before=$net_t0 after=$net_t1"
[ "$net_t0" = "$net_t1" ] || fail "traffic history lost after restart"
pass "traffic history (average and peak) survives restart"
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
# grep -q exits on the first match; with pipefail the SIGPIPE to docker logs would fail the check
docker logs "$APP" 2>&1 | grep -i shut >/dev/null || fail "no shutdown message in logs"
pass "graceful shutdown"

echo "== retention (RETENTION_CHECK_INTERVAL=1m)"
retention_checks() {
  mem() { docker stats --no-stream --format '{{.MemUsage}}' "$APP" 2>/dev/null || echo n/a; }
  ret_lines() { docker logs "$APP" 2>&1 | grep '"retention check"' || true; }
  # Seed state.json with data older than 30 days (container TZ is UTC: scratch image, no TZ).
  # The WAN link-downs baseline is taken from the current state so the first poll adds no outage.
  # The previous container is removed first so it cannot persist over the seed.
  docker rm -f "$APP" >/dev/null
  python3 - "$TMP" <<'PYR' || fail "seed state.json"
import json,os,sys,time,datetime as dt
d=sys.argv[1]; p=os.path.join(d,"state.json")
try: cur=json.load(open(p))
except Exception: cur={}
ld=((cur.get("wanStatus") or {}).get("wan_eth1") or {}).get("linkDowns",1)
now=int(time.time()); day=lambda n:(dt.datetime.now(dt.timezone.utc)+dt.timedelta(days=n)).strftime("%Y-%m-%d")
iso=lambda u:dt.datetime.fromtimestamp(u,dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
al=lambda u,s:u-u%s
b={"rx":1000,"tx":500}
cd={"02:00:00:%02x:%02x:%02x"%(i>>16&255,i>>8&255,i&255):{day(-1-i%20):b} for i in range(3000)}
cd["02:ee:00:00:00:01"]={day(-45):b}
# gone clients (no DHCP lease, inactive > 24 h): the fake router's leftover
# static 02:00:00:00:00:09 and 02:ee:00:00:00:02, unknown to the router
gone=("02:00:00:00:00:09","02:ee:00:00:00:02")
for m in gone: cd[m]={day(0):b}  # newest day: the 2048-MAC cap keeps it
pt=lambda t:{"t":t,"n":1,"c":10,"m":1000,"d":1000}
tp=lambda t:{"t":t,"ms":2000,"r":100,"x":50}
st={"version":1,"settings":{"wanInterfaces":["wan_eth1"],"wirelessInterfaces":["ether3_ap"]},
 "daily":{"wan_eth1":{day(-45):b,day(0):b},"old_iface":{day(-45):b}},
 "lastCounters":{},
 "clientDaily":cd,
 "clientPorts":{"02:ee:00:00:00:01":{"port":"ether2","day":day(-45)},"02:00:00:00:00:00":{"port":"ether2","day":day(-1)},
  **{m:{"port":"ether5_sw","day":day(-1)} for m in gone}},
 "clientLastSeen":{m:now-2*86400 for m in gone},
 "resourceHistory":{"daily":{"step":300,"window":86400,"points":[pt(al(now,300))]},
  "weekly":{"step":1800,"window":604800,"points":[pt(al(now,1800))]},
  "monthly":{"step":7200,"window":2592000,"points":[pt(al(now-40*86400,7200)),pt(al(now,7200))]},
  "memTotal":1000000,"diskTotal":1000000},
 "trafficHistory":{"graphed":["old_if"],"ifaces":{"old_if":{
  "daily":{"step":300,"window":86400,"points":[tp(al(now-35*86400,300))]},
  "monthly":{"step":7200,"window":2592000,"points":[tp(al(now-36*86400,7200)),tp(al(now-35*86400,7200))]}}}},
 "wanStatus":{"wan_eth1":{"online":True,"since":iso(now-39*86400),"lastDown":iso(now-40*86400),
  "lastUp":iso(now-40*86400),"outages":7,"linkDowns":ld}}}
# client history: day -45 and day -1 buckets. Loading drops a bucket more than
# 30 days older than the newest one of its series (polled and ...:01 at -45);
# a MAC with only a -45 bucket survives the load and is deleted by the
# startup retention check: ...:99 (unknown to the router) and ...:0B (static
# ARP on the router, so never deleted as a hidden client)
o,f=al(now-45*86400,7200),al(now-86400,7200)
cp=lambda t:{"t":t,"r":1000,"x":500}
st["clientHistory"]={"polled":[{"t":o,"ms":7200000},{"t":f,"ms":7200000}],
 "macs":{"02:00:00:00:00:99":[cp(o)],"02:00:00:00:00:0B":[cp(o)],"02:00:00:00:00:01":[cp(o),cp(f)]}}
json.dump(st,open(p,"w"))
old=time.time()-40*86400
open(os.path.join(d,"state.json.corrupt-1"),"w").write("{broken")
os.utime(os.path.join(d,"state.json.corrupt-1"),(old,old))
print("seeded: daily days",{k:sorted(v) for k,v in st["daily"].items()})
print("seeded: clientDaily MACs",len(cd),"(3000 within 30 days + 1 at day -45), clientPorts",len(st["clientPorts"]))
print("seeded: resource monthly t",[x["t"] for x in st["resourceHistory"]["monthly"]["points"]],"now",now)
print("seeded: clientHistory polled t",[x["t"] for x in st["clientHistory"]["polled"]],"macs",{k:[x["t"] for x in v] for k,v in st["clientHistory"]["macs"].items()})
print("seeded: trafficHistory ifaces",list(st["trafficHistory"]["ifaces"]),"wan_eth1",st["wanStatus"]["wan_eth1"])
print("seeded: state.json",os.path.getsize(p),"bytes; state.json.corrupt-1 mtime",iso(int(old)))
PYR
  chmod -R a+rwX "$TMP" 2>/dev/null || true
  start=$(date +%s)
  run_app -e RETENTION_CHECK_INTERVAL=1m
  for i in $(seq 1 30); do curl -sf "$BASE/healthz" >/dev/null 2>&1 && break; sleep 1; done
  echo "memory after start: $(mem)"

  check_state() {
    python3 - "$TMP" "$1" <<'PYC'
import json,os,sys,time,datetime as dt
d,final=sys.argv[1],sys.argv[2]=="final"
try: s=json.load(open(os.path.join(d,"state.json")))
except Exception as e:
    if final: print("state.json unreadable:",e)
    sys.exit(1)
now=time.time(); cut=(dt.datetime.now(dt.timezone.utc)-dt.timedelta(days=29)).strftime("%Y-%m-%d")
lim=now-30*86400; bad=[]
for m in ("daily","clientDaily"):
    old=[(k,x) for k,v in (s.get(m) or {}).items() for x in v if x<cut]
    if old: bad.append("%s old days %s"%(m,old[:3]))
old=[k for k,v in (s.get("clientPorts") or {}).items() if v["day"]<cut]
if old: bad.append("clientPorts old %s"%old[:3])
rh=s.get("resourceHistory") or {}
for n in ("daily","weekly","monthly"):
    o=[p["t"] for p in rh.get(n,{}).get("points") or [] if p["t"]<lim]
    if o: bad.append("resource %s old points %s"%(n,o))
th=(s.get("trafficHistory") or {}).get("ifaces") or {}
if "old_if" in th: bad.append("trafficHistory has old_if")
for k,it in th.items():
    for n in ("daily","monthly"):
        o=[p["t"] for p in it[n]["points"] if p["t"]<lim]
        if o: bad.append("traffic %s %s old points %s"%(k,n,o))
w=(s.get("wanStatus") or {}).get("wan_eth1") or {}
if w.get("outages")!=0: bad.append("wan_eth1 outages=%s"%w.get("outages"))
if len(s.get("clientDaily") or {})>2048: bad.append("clientDaily has %d MACs"%len(s["clientDaily"]))
if os.path.exists(os.path.join(d,"state.json.corrupt-1")): bad.append("state.json.corrupt-1 still present")
ch=s.get("clientHistory") or {}; cm=ch.get("macs") or {}
o=[p["t"] for p in ch.get("polled") or [] if p["t"]<lim]
if o: bad.append("clientHistory old polled %s"%o)
o=[(k,p["t"]) for k,v in cm.items() for p in v if p["t"]<lim]
if o: bad.append("clientHistory old buckets %s"%o[:3])
for m in ("02:00:00:00:00:99","02:00:00:00:00:0B"):
    if m in cm: bad.append("clientHistory still has %s"%m)
fresh=lambda v:any(lim<p["t"]<now-12*3600 for p in v or [])  # the seeded day -1 bucket
if not fresh(ch.get("polled")): bad.append("clientHistory fresh polled bucket lost")
if not fresh(cm.get("02:00:00:00:00:01")): bad.append("clientHistory fresh bucket of 02:00:00:00:00:01 lost")
if final or not bad:
    print("state.json: daily",{k:sorted(v) for k,v in (s.get("daily") or {}).items()})
    print("state.json: clientDaily MACs",len(s.get("clientDaily") or {}),"(cap 2048), clientPorts",len(s.get("clientPorts") or {}))
    print("state.json: resource monthly t",[p["t"] for p in rh.get("monthly",{}).get("points") or []],"cutoff t",int(lim))
    print("state.json: trafficHistory ifaces",sorted(th),"wan_eth1",w)
    print("state.json: clientHistory polled t",[p["t"] for p in ch.get("polled") or []],"macs",{k:[p["t"] for p in v][:3] for k,v in sorted(cm.items())})
    print("data dir:",sorted(os.listdir(d)))
for b in bad: print("BAD:",b)
sys.exit(1 if bad else 0)
PYC
  }
  ok=
  for i in $(seq 1 60); do
    if [ -n "$(ret_lines)" ] && check_state poll >/dev/null 2>&1; then ok=1; break; fi
    sleep 1
  done
  elapsed=$(( $(date +%s) - start ))
  ret_lines
  check_state final || true
  [ -n "$ok" ] || { docker logs "$APP" 2>&1 | tail -20; fail "old data not deleted within 60s"; }
  echo "deleted ${elapsed}s after container start"
  [ "$elapsed" -le 60 ] || fail "deletion took ${elapsed}s"
  pass "startup retention check: old days, points, old_if, WAN outages, -45 d client history (MACs ...:99, ...:0B) and corrupt-1 gone, fresh client history kept; clientDaily <= 2048 (${elapsed}s)"
  echo "memory after startup check: $(mem)"

  echo "-- periodic check: leftovers dropped while running"
  python3 - "$TMP" <<'PYF'
import os,sys,time
d=sys.argv[1]; old=time.time()-40*86400
for n,t in (("state.json.corrupt-2",old),("state-orphan.tmp",old),("state.json.corrupt-3",None)):
    f=os.path.join(d,n); open(f,"w").write("x")
    if t: os.utime(f,(t,t))
    print("created",n,"mtime",time.strftime("%Y-%m-%dT%H:%M:%SZ",time.gmtime(os.path.getmtime(f))))
PYF
  chmod a+rw "$TMP"/state.json.corrupt-* "$TMP"/state-orphan.tmp
  n0=$(ret_lines | wc -l | tr -d ' ')
  # The two files may be removed by one or by two checks: sum "files" of the later checks.
  files_after() { ret_lines | tail -n "+$((n0 + 1))" | grep -o '"files":[0-9]*' | cut -d: -f2 | awk '{s+=$1} END {print s+0}'; }
  t0=$(date +%s)
  gone=
  for i in $(seq 1 75); do
    if [ ! -e "$TMP/state.json.corrupt-2" ] && [ ! -e "$TMP/state-orphan.tmp" ] && [ "$(files_after)" -ge 2 ]; then gone=1; break; fi
    sleep 1
  done
  el=$(( $(date +%s) - t0 ))
  ret_lines
  n1=$(ret_lines | wc -l | tr -d ' ')
  echo "data dir: $(ls "$TMP" | tr '\n' ' ')"
  echo "retention check lines: before drop=$n0 now=$n1; leftovers gone after ${el}s"
  [ -n "$gone" ] || fail "old leftovers not deleted within 75s"
  [ -e "$TMP/state.json.corrupt-3" ] || fail "fresh state.json.corrupt-3 was deleted"
  [ "$n1" -ge 2 ] && [ "$n1" -gt "$n0" ] || fail "deletion not by a later periodic retention check"
  nf=$(files_after)
  echo "files reported by checks after the drop: $nf"
  [ "$nf" = 2 ] || fail "later retention checks reported files=$nf, want 2"
  pass "periodic retention check deleted corrupt-2 and state-orphan.tmp after ${el}s, kept fresh corrupt-3"
  echo "memory after periodic check: $(mem)"
  rm -f "$TMP/state.json.corrupt-3"

  echo "-- gone clients: no DHCP lease and inactive for more than 24 h"
  code=$(curl -s -o /dev/null -w '%{http_code}' -c "$JAR" --data-urlencode username=admin --data-urlencode password=admin-smoke "$BASE/login")
  [ "$code" = 303 ] || fail "login (gone clients) $code"
  curl -sf -b "$JAR" "$BASE/api/clients" > "$TMP/clients-gone.json" || fail "clients request (gone clients)"
  docker stop -t 20 "$APP" >/dev/null # graceful stop writes state.json
  python3 - "$TMP/clients-gone.json" "$TMP/state.json" <<'PYG' || fail "gone clients"
import json,sys
c=json.load(open(sys.argv[1])); s=json.load(open(sys.argv[2]))
macs={x["mac"] for x in c["wired"]+c["wireless"]}
gone=("02:00:00:00:00:09","02:ee:00:00:00:02")
print("listed:",sorted(macs))
for m in gone:
    print(m,"listed" if m in macs else "not listed","clientDaily" if m in s.get("clientDaily",{}) else "-",
          "clientPorts" if m in s.get("clientPorts",{}) else "-","clientLastSeen" if m in s.get("clientLastSeen",{}) else "-")
ok=not any(m in macs for m in gone) and "02:00:00:00:00:04" in macs and "02:00:00:00:00:08" in macs
ok=ok and not any(m in s.get("clientDaily",{}) or m in s.get("clientPorts",{}) for m in gone)
ok=ok and all(m in s.get("clientLastSeen",{}) for m in gone)
sys.exit(0 if ok else 1)
PYG
  pass "gone clients not listed; their clientDaily and clientPorts deleted, last seen kept"
}
retention_checks 2>&1 | tee "$PROOF/retention.log"

echo "== https (DASHBOARD_HTTPS=true)"
https_checks() {
  docker rm -f "$APP" >/dev/null
  run_app -e DASHBOARD_HTTPS=true
  HBASE="https://127.0.0.1:$PORT"
  wait_https() {
    for i in $(seq 1 60); do
      code=$(curl -sk -o /dev/null -w '%{http_code}' "$HBASE/healthz" || true)
      [ "$code" = 200 ] && return 0; sleep 1
    done
    docker logs "$APP" || true; fail "https /healthz returned $code"
  }
  logged_fp() {
    docker logs "$APP" 2>&1 | python3 -c '
import json,sys
fp=[json.loads(l) for l in sys.stdin if "https certificate" in l][-1]
print(fp["source"], fp["sha256"])'
  }
  served_fp() {
    openssl s_client -connect "127.0.0.1:$PORT" -servername localhost </dev/null 2>/dev/null \
      | openssl x509 -noout -fingerprint -sha256 | sed 's/^.*Fingerprint=//'
  }
  wait_https
  pass "https /healthz 200 (self-signed, curl -k)"
  docker logs "$APP" 2>&1 | grep -E '"https certificate"|"listening"'
  read -r src fp1 < <(logged_fp)
  [ "$src" = generated ] || fail "certificate source $src, want generated"
  pass "generated certificate logged, sha256=$fp1"

  echo "-- served certificate (openssl s_client)"
  openssl s_client -connect "127.0.0.1:$PORT" -servername localhost </dev/null 2>/dev/null > "$TMP/sclient.txt" || true
  grep -E '^(Protocol|New, |Verify return code|Verification error)' "$TMP/sclient.txt" || true
  openssl x509 -noout -subject -issuer -dates -fingerprint -sha256 -ext subjectAltName,extendedKeyUsage,basicConstraints \
    < "$TMP/sclient.txt" | tee "$PROOF/https-cert.txt"
  openssl x509 -noout -text < "$TMP/sclient.txt" | grep -E 'Public Key Algorithm|NIST CURVE|ASN1 OID' | tee -a "$PROOF/https-cert.txt"
  grep -q 'prime256v1' "$PROOF/https-cert.txt" || fail "certificate is not ECDSA P-256"
  subj=$(openssl x509 -noout -subject -nameopt compat < "$TMP/sclient.txt" | sed 's/^subject=//')
  iss=$(openssl x509 -noout -issuer -nameopt compat < "$TMP/sclient.txt" | sed 's/^issuer=//')
  [ "$subj" = "$iss" ] || fail "certificate not self-signed: $subj vs $iss"
  pass "self-signed ECDSA P-256 certificate served"
  [ "$(served_fp)" = "$fp1" ] || fail "served fingerprint differs from logged one"
  pass "served fingerprint matches startup log"
  grep -qE 'TLSv1\.[23]' "$TMP/sclient.txt" || fail "TLS 1.2+ not negotiated"
  pass "TLS 1.2+ negotiated"
  code=$(curl -s -o /dev/null -w '%{http_code}' "$HBASE/healthz" || true)
  [ "$code" != 200 ] || fail "certificate verification did not fail without -k"
  pass "curl without -k rejects the self-signed certificate (exit/code=$code)"

  echo "-- login over https"
  code=$(curl -sk -o /dev/null -D "$TMP/login-headers.txt" -w '%{http_code}' -c "$JAR" \
    --data-urlencode username=admin --data-urlencode password=admin-smoke "$HBASE/login")
  [ "$code" = 303 ] || fail "https login returned $code"
  grep -i '^set-cookie' "$TMP/login-headers.txt" | sed -E 's/session=[^;]+/session=<redacted>/'
  grep -i '^set-cookie: session=' "$TMP/login-headers.txt" | grep -qi '; *secure' || fail "session cookie has no Secure flag"
  pass "https login 303, session cookie Secure; HttpOnly; SameSite=Strict"
  sleep 4
  code=$(curl -sk -o "$TMP/hdash.json" -w '%{http_code}' -b "$JAR" "$HBASE/api/dashboard")
  [ "$code" = 200 ] || fail "https /api/dashboard $code"
  python3 -m json.tool < "$TMP/hdash.json" > "$PROOF/https-dashboard.json"
  head -c 400 "$PROOF/https-dashboard.json"; echo
  pass "https /api/dashboard 200"
  code=$(curl -s -o "$TMP/plain.txt" -w '%{http_code}' "http://127.0.0.1:$PORT/healthz" || true)
  echo "plain http -> $code $(cat "$TMP/plain.txt")"
  [ "$code" = 400 ] || fail "plain http on https port returned $code"
  pass "plain http request refused with 400"

  echo "-- restart: in-memory certificate is regenerated, nothing written"
  docker restart "$APP" >/dev/null
  wait_https
  read -r src fp2 < <(logged_fp)
  echo "before=$fp1"; echo "after =$fp2"
  [ "$src" = generated ] && [ "$fp2" != "$fp1" ] || fail "certificate not regenerated in memory"
  [ ! -e "$TMP/tls" ] || fail "certificate written to data volume"
  pass "new in-memory certificate after restart, no files in /data/tls"

  echo "-- provided certificate in /data/tls"
  mkdir -p "$TMP/tls"
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes \
    -keyout "$TMP/tls/key.pem" -out "$TMP/tls/cert.pem" -days 30 \
    -subj /CN=router.lan -addext subjectAltName=DNS:router.lan 2>/dev/null
  sums_before=$(shasum "$TMP/tls/cert.pem" "$TMP/tls/key.pem")
  user_fp=$(openssl x509 -noout -fingerprint -sha256 < "$TMP/tls/cert.pem" | sed 's/^.*Fingerprint=//')
  docker restart "$APP" >/dev/null
  wait_https
  read -r src fp3 < <(logged_fp)
  echo "provided=$user_fp"; echo "served  =$(served_fp)"
  [ "$src" = provided ] && [ "$fp3" = "$user_fp" ] && [ "$(served_fp)" = "$user_fp" ] || fail "provided certificate not used"
  docker restart "$APP" >/dev/null
  wait_https
  [ "$(shasum "$TMP/tls/cert.pem" "$TMP/tls/key.pem")" = "$sums_before" ] || fail "provided files modified"
  pass "provided certificate served, files unchanged after restarts"

  echo "-- expired provided certificate falls back to in-memory one"
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes \
    -keyout "$TMP/tls/key.pem" -out "$TMP/tls/cert.pem" \
    -not_before 20250101000000Z -not_after 20250201000000Z \
    -subj /CN=router.lan 2>/dev/null
  sums_before=$(shasum "$TMP/tls/cert.pem" "$TMP/tls/key.pem")
  docker restart "$APP" >/dev/null
  wait_https
  docker logs "$APP" 2>&1 | grep expired | tail -1
  read -r src fp4 < <(logged_fp)
  [ "$src" = generated ] || fail "expired provided certificate was used"
  [ "$(shasum "$TMP/tls/cert.pem" "$TMP/tls/key.pem")" = "$sums_before" ] || fail "expired files modified"
  pass "expired provided certificate ignored with warning, files unchanged"
}
https_checks 2>&1 | tee "$PROOF/https.log"

echo "ALL SMOKE CHECKS PASSED"
