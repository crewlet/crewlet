set -u
mkdir -p /tmp/c/img/bin /tmp/c/bin; chmod -R a+rX /tmp/c
date +%T; CGO_ENABLED=0 go build -trimpath -o /tmp/c/crewlet ./cmd/crewlet || exit 1; date +%T
printf '#!/bin/sh\necho "2.9.0 (Claude Code)"\n' > /tmp/c/img/bin/claude; chmod 755 /tmp/c/img/bin/claude; cp /tmp/c/img/bin/claude /tmp/c/bin/claude
printf 'FROM docker.io/alpine/git:latest\nCOPY bin/claude /usr/local/bin/claude\nENTRYPOINT []\n' > /tmp/c/img/Dockerfile
docker build -q -t localhost/standin:1 /tmp/c/img || exit 1
cat > /tmp/c/node.sh <<'N'
# node.sh NAME RUNTIME HOST PORT EXTERNAL [PUBLICHOST PUBLICPORT PUBLICURL]   (the environment is the caller's)
N=$1 RT=$2 HOST=$3 PORT=$4 EXT=$5 PH=${6:-} PP=${7:-} PU=${8:-}
D=/tmp/n/$N; mkdir -p $D
KEY=$(head -c 32 /dev/urandom | base64)
cat > $D/crewlet.yaml <<Y
node: {id: $N}
store: {path: $D/acme.db}
stream: {store_dir: $D/stream}
api:
  host: $HOST
  port: $PORT
  external_url: $EXT
$( [ -n "$PH" ] && printf '  public: {host: %s, port: %s, external_url: "%s"}\n' "$PH" "$PP" "$PU" )
  auth:
    admin: serve
    tokens: [{id: founder, token: trial-token-long-enough-for-a-node, grants: [admin]}]
secrets:
  active_key_id: k1
  keys: [{id: k1, material: "$KEY"}]
Y
cat > $D/company.yaml <<Y
name: Trial
mission: See what a box reaches
providers:
  llm:
    default: {model: sonnet, auth: {mode: api-key}}
  sandbox:
    local: {runtime: $RT, image: "localhost/standin:1", state_dir: $D/boxes}
    default_run_in: container
roles:
  - {name: Founder, handle: founder, kind: human, manages: [swe]}
  - {name: SWE, handle: swe, goal: Build, backstory: Builds}
Y
export PATH=/tmp/c/bin:$PATH ANTHROPIC_API_KEY=sk-ant-trial
/tmp/c/crewlet validate -config $D/crewlet.yaml -company $D/company.yaml 2>&1 | tail -n 12 | cut -c1-400 > $D/validate
exec /tmp/c/crewlet run -config $D/crewlet.yaml -company $D/company.yaml -log-format json > $D/log 2>&1
N
cat > /tmp/c/watch.py <<'W'
import json, sys, time, urllib.request
url, secs = sys.argv[1], float(sys.argv[2])
def ask(path):
    r = urllib.request.Request(url + path, headers={"Authorization": "Bearer trial-token-long-enough-for-a-node"})
    return json.load(urllib.request.urlopen(r, timeout=5))
last, t0 = None, time.time()
while time.time() - t0 < secs:
    try:
        c = (ask("/llm/runners")["nodes"] or [{}])[0].get("container") or {}
        now = (c.get("state"), c.get("detail"), c.get("fix"))
    except Exception as e:
        now = (type(e).__name__, str(e)[:120], None)
    if now != last: print("  +%5.1fs" % (time.time() - t0), *[x for x in now if x], sep=" | ", flush=True); last = now
    time.sleep(0.5)
try:
    f = ask("/fleet")
    print("  seats:", json.dumps([{k: n.get(k) for k in ("node_id", "seats", "lacks") if k in n} for n in f.get("nodes", [])])[:700])
    print("  not running anywhere:", json.dumps(f.get("unplaceable"))[:700])
except Exception as e: print("  fleet:", e)
W
cat > /tmp/c/said.py <<'S'
import json, re, sys
from datetime import datetime
first, seen = None, {}
for line in open(sys.argv[1], errors="replace"):
    try: d = json.loads(line)
    except ValueError: continue
    try: at = datetime.fromisoformat(d["time"].replace("Z", "+00:00"))
    except (KeyError, ValueError): continue
    first = first or at
    m = d.get("msg", "")
    if not re.match(r"fleet_address|executor_bridge|api_nodes|engine_started|config_refused|seat_(claimed|acquired|started|taken|held)|presence_claimed|error$", m): continue
    rest = json.dumps({k: v for k, v in d.items() if k not in ("time", "level", "msg")})[:330]
    key = (m, rest); seen.setdefault(key, [(at - first).total_seconds(), 0]); seen[key][1] += 1
for (m, rest), (at, n) in sorted(seen.items(), key=lambda x: x[1][0])[:14]: print("  log +%5.1fs %dx %s %s" % (at, n, m, rest))
S
said() { python3 /tmp/c/said.py "$1"; }

A=$(ip -4 route get 1.1.1.1 | sed -n 's/.* src \([0-9.]*\).*/\1/p'); G=$(docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}'); echo "the machine is $A, its containers' gateway $G"; docker version -f '{{.Server.Version}}'
try() { N=$1; URL=$2; SECS=$3; shift 3; echo "=== $N"; setsid env "${ENVS[@]}" bash /tmp/c/node.sh "$N" "$@" & P=$!; python3 /tmp/c/watch.py "$URL" "$SECS"; cat /tmp/n/$N/validate | sed 's/^/  validate: /'; said /tmp/n/$N/log; kill -TERM $P; wait $P; echo "  ended $?"; }
ENVS=(X=1)
try own-address       http://$A:18080 75 docker 0.0.0.0 18080 http://$A:18080
try public-listener   http://127.0.0.1:18080 60 docker 127.0.0.1 18080 http://127.0.0.1:18080 $G 18443 http://$G:18443
try loopback          http://127.0.0.1:18080 45 docker 127.0.0.1 18080 http://localhost:18080
(cd /tmp/c/img && python3 -m http.server 18999 --bind 0.0.0.0 > /dev/null 2>&1 & echo $! > /tmp/other.pid)
try somebody-else     http://127.0.0.1:18080 45 docker 0.0.0.0 18080 http://$A:18999
kill $(cat /tmp/other.pid); date +%T
