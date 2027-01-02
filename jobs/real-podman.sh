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

docker save localhost/standin:1 -o /tmp/c/standin.tar
cat > /tmp/c/inpod.sh <<'IN'
set -u
A=$(sed -n 's/^\([0-9.]*\)\t.*/\1/p' /etc/hosts | grep -v '^127' | head -n 1); I=localhost/standin:1
env | grep -i 'contain\|podman\|XDG\|^HOME' | sed 's/^/   env: /'
for f in $(find /usr/share/containers /etc/containers ~/.config/containers -name '*.conf' 2>/dev/null | grep 'containers.*conf'); do echo "   file $f"; grep -v '^ *#\|^ *$' "$f" | head -n 30 | sed 's/^/      /'; done
mkdir -p ~/.config/containers/containers.conf.d; printf '[containers]\nnetns = "private"\n' > ~/.config/containers/containers.conf.d/99-ordinary.conf   # as on an ordinary machine, read after the image's own
podman --version; podman load -q -i /tmp/c/standin.tar; podman info -f 'rootless {{.Host.Security.Rootless}}, network by {{.Host.RootlessNetworkCmd}}'
echo "the machine is $A, and a container's own addresses are:"; podman run --rm $I ip -4 -o addr | cut -c1-90; podman run --rm $I cat /etc/hosts | sed 's/^/   /'
touch /tmp/s/up
for N in own-address named; do
  until [ -e /tmp/s/go.$N ]; do sleep 0.2; done
  [ $N = named ] && export CREWLET_MCP_BRIDGE_URL=http://host.containers.internal:18080 CREWLET_BOX_GIT_URL=http://host.containers.internal:18080/box/git
  bash /tmp/c/node.sh $N podman 0.0.0.0 18080 http://$A:18080 & P=$!
  until [ -e /tmp/s/end.$N ]; do sleep 0.2; done
  cp /tmp/n/$N/validate /tmp/s/validate.$N; cp /tmp/n/$N/log /tmp/s/log.$N; kill -TERM $P; wait $P; echo "$N ended $?"; touch /tmp/s/over.$N
done
IN
chmod -R a+rX /tmp/c; mkdir -p /tmp/s; chmod 777 /tmp/s
docker run -d --name pod --privileged --user podman -v /tmp/c:/tmp/c:ro -v /tmp/s:/tmp/s quay.io/podman/stable:latest bash /tmp/c/inpod.sh > /dev/null || exit 1
A=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' pod)
for i in $(seq 120); do [ -e /tmp/s/up ] && break; sleep 1; done; docker logs pod 2>&1 | cut -c1-240; [ -e /tmp/s/up ] || exit 1
try() { N=$1; SECS=$2; echo "=== $N"; touch /tmp/s/go.$N; python3 /tmp/c/watch.py http://$A:18080 "$SECS"; touch /tmp/s/end.$N; for i in $(seq 60); do [ -e /tmp/s/over.$N ] && break; sleep 1; done; sed 's/^/  validate: /' /tmp/s/validate.$N; said /tmp/s/log.$N; }
try own-address 60
try named 60
docker logs pod 2>&1 | tail -n 2; date +%T
