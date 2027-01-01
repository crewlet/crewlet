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

docker save localhost/standin:1 -o /tmp/c/standin.tar; chmod -R a+rX /tmp/c
docker run -d --name pod --privileged --user podman -v /tmp/c:/tmp/c:ro quay.io/podman/stable:latest sleep 3000 > /dev/null || exit 1
A=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' pod); echo "the machine is $A"
docker exec -u root pod sed -i 's/^netns *= *"host"/netns="private"/' /etc/containers/containers.conf; docker exec pod bash -c 'sed -i "s/^netns *= *\"host\"/netns=\"private\"/" ~/.config/containers/containers.conf 2>/dev/null; grep -n "^netns" /etc/containers/containers.conf ~/.config/containers/containers.conf'
docker exec pod podman --version; docker exec pod podman load -q -i /tmp/c/standin.tar; echo "a container's own addresses:"; docker exec pod podman run --rm localhost/standin:1 ip -4 -o addr; docker exec pod podman run --rm localhost/standin:1 cat /etc/hosts; docker exec pod podman info -f '{{.Host.Security.Rootless}} {{.Host.RootlessNetworkCmd}}'
try() { N=$1; SECS=$2; shift 2; echo "=== $N"; docker exec -d $ENVS pod bash /tmp/c/node.sh "$N" podman 0.0.0.0 18080 http://$A:18080; python3 /tmp/c/watch.py http://$A:18080 "$SECS"; docker exec pod cat /tmp/n/$N/validate | sed 's/^/  validate: /'; docker exec pod cat /tmp/n/$N/log > /tmp/log.$N; said /tmp/log.$N; docker exec pod bash -c 'for p in /proc/[0-9]*; do [ "$(readlink $p/exe)" = /tmp/c/crewlet ] && kill -TERM ${p#/proc/}; done; true'; sleep 12; }
ENVS=""
try own-address 90
ENVS="-e CREWLET_MCP_BRIDGE_URL=http://host.containers.internal:18080 -e CREWLET_BOX_GIT_URL=http://host.containers.internal:18080/box/git"
try named 75
date +%T
