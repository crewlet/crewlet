set -u
mkdir -p /tmp/c/img; date +%T; CGO_ENABLED=0 go build -trimpath -o /tmp/c/img/crewlet ./cmd/crewlet || exit 1; date +%T
printf '#!/bin/sh\necho "2.9.0 (Claude Code)"\n' > /tmp/c/standin; chmod 755 /tmp/c/standin
cat > /tmp/c/img/Dockerfile <<'D'
FROM ubuntu:24.04
RUN apt-get update -q > /dev/null && apt-get install -qy git procps > /dev/null 2>&1 && useradd -m -s /bin/bash crewlet
COPY crewlet /usr/local/bin/crewlet
USER crewlet
WORKDIR /home/crewlet
CMD ["sleep", "infinity"]
D
docker build -q -t machine /tmp/c/img || exit 1
docker pull -q caddy:2 > /dev/null; docker pull -q nats:2 > /dev/null
cat > /tmp/c/trial.py <<'W'
import base64, json, os, re, subprocess, sys, time, urllib.request, urllib.error
TOKEN, bad = "trial-token-long-enough-for-a-node", []
def sh(*a, **k):
    r = subprocess.run(a, capture_output=True, text=True, **k); return (r.stdout + r.stderr).strip()
def say(*a): print("   ", *a, flush=True)
def want(what, ok, more=""):
    print("  %s %s %s" % ("ok  " if ok else "BAD ", what, more), flush=True)
    if not ok: bad.append(what)
def until(what, secs, f):
    t0 = time.time()
    while time.time() - t0 < secs:
        try: got = f()
        except Exception as e: got = None; why = repr(e)[:200]
        else: why = ""
        if got: want(what, True, "after %.1f s" % (time.time() - t0)); return got
        time.sleep(0.5)
    want(what, False, "not within %d s %s" % (secs, why)); return None
def put(box, path, text): subprocess.run(["docker", "exec", "-i", box, "sh", "-c", "umask 077; mkdir -p $(dirname %s); cat > %s" % (path, path)], input=text, text=True, check=True)
def machine(name, net, *more): sh("docker", "rm", "-f", name); r = sh("docker", "run", "-d", "--name", name, "--hostname", name, "--network", net, *more, "machine"); return r
def starts(box, line, log, env=()): subprocess.run(["docker", "exec", "-d", *sum((["-e", e] for e in env), []), box, "bash", "-lc", line + " > " + log + " 2>&1; echo \"ended $?\" >> " + log], check=True)
def ip(box): return sh("docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", box)
def hide(t): return re.sub(r'(material: |"material":\s*|token: )"?[A-Za-z0-9+/=_-]{16,}"?', r'\1<hidden>', t)

def trial(name, kind):
    print("=== " + name, flush=True)
    net = "n" + kind; sh("docker", "network", "create", net)
    ext = {"http": "http://core:8000", "https": "https://crewlet.test", "nats": "http://core:8000"}[kind]
    machine("core", net); key = base64.b64encode(os.urandom(32)).decode()
    stream = "{store_dir: /home/crewlet/stream}"
    if kind == "nats":
        sh("docker", "rm", "-f", "broker"); open("/tmp/c/nats.conf", "w").write("max_payload: 8MB\njetstream {}\nauthorization { token: broker-token-of-the-trial }\n")
        sh("docker", "run", "-d", "--name", "broker", "--hostname", "broker", "--network", net, "-v", "/tmp/c/nats.conf:/etc/nats/trial.conf:ro", "nats:2", "-c", "/etc/nats/trial.conf")
        stream = "{type: nats, url: 'nats://broker:4222', token: broker-token-of-the-trial}"
    put("core", "/home/crewlet/conf/crewlet.yaml", """node: {id: core-1}
store: {path: /home/crewlet/acme.db}
stream: %s
api:
  host: 0.0.0.0
  port: 8000
  external_url: %s
  auth: {admin: serve, tokens: [{id: founder, token: %s, grants: [admin]}]}
secrets: {active_key_id: k1, keys: [{id: k1, material: "%s"}]}
""" % (stream, ext, TOKEN, key))
    put("core", "/home/crewlet/conf/company.yaml", """name: Trial
mission: See a server join
providers:
  llm:
    default: {model: sonnet, auth: {mode: api-key, api_key: "${MODEL_KEY}"}}
  sandbox:
    local: {state_dir: /home/crewlet/boxes}
    default_run_in: direct
roles:
  - {name: Founder, handle: founder, kind: human, manages: [swe]}
  - {name: SWE, handle: swe, goal: Build, backstory: Builds}
""")
    starts("core", "crewlet run -config conf/crewlet.yaml -company conf/company.yaml -log-format json", "core.log", ["MODEL_KEY=sk-ant-trial"])
    base = "http://%s:8000" % ip("core")
    def ask(method, path, body=None, raw=None):
        data = raw if raw is not None else json.dumps(body).encode() if body is not None else None
        q = urllib.request.Request(base + path, data=data, method=method, headers={"Authorization": "Bearer " + TOKEN, "Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(q, timeout=15) as r: return r.status, json.loads(r.read() or b"null")
        except urllib.error.HTTPError as e:
            t = e.read().decode(errors="replace")
            try: return e.code, json.loads(t)
            except ValueError: return e.code, t[:300]
    if not until("the company runs", 90, lambda: ask("GET", "/ready")[0] == 200): say(sh("docker", "exec", "core", "tail", "-n", "12", "core.log")[:3000]); return
    env = []
    if kind == "https":
        sh("docker", "rm", "-f", "front"); put("core", "/home/crewlet/Caddyfile", "crewlet.test {\n  tls internal\n  reverse_proxy core:8000\n}\n")
        open("/tmp/c/Caddyfile", "w").write("crewlet.test {\n  tls internal\n  reverse_proxy core:8000\n}\n")
        sh("docker", "run", "-d", "--name", "front", "--network", net, "--network-alias", "crewlet.test", "-v", "/tmp/c/Caddyfile:/etc/caddy/Caddyfile:ro", "caddy:2")
        root = until("the proxy has its certificate", 30, lambda: (lambda t: t if "BEGIN CERT" in t else None)(sh("docker", "exec", "front", "cat", "/data/caddy/pki/authorities/local/root.crt")))
    def fleet(): return ask("GET", "/fleet")[1]
    def node(id): return next((n for n in fleet()["nodes"] if n["id"] == id), None)
    def brief(n): return json.dumps({k: n.get(k) for k in ("id", "roles", "seats", "lacks", "version", "broker") if k in n})[:600]
    f = fleet(); say("before:", *[brief(n) for n in f["nodes"]]); say("no server for:", json.dumps(f.get("unplaceable"))[:500])
    st, made = ask("POST", "/fleet/joins"); want("a line is made", st == 201, str(st)); line, code = made["command"], made["code"]
    say("the line:", line.replace(code, code.split("-")[0] + "-<secret>")); [say("warning:", w) for w in made["warnings"]]
    machine("build-box", net); machine("stranger", net)
    if kind == "https":
        for b in ("build-box", "stranger"): put(b, "/home/crewlet/root.crt", root + "\n")
        env = ["SSL_CERT_FILE=/home/crewlet/root.crt"]
    log = lambda b="build-box", f="crewlet/join.log": sh("docker", "exec", b, "cat", f).replace(code, "<code>")
    sh("docker", "exec", "build-box", "mkdir", "crewlet")
    starts("build-box", "cd crewlet && " + line, "join.log", env)
    join = until("it asked", 30, lambda: next((j for j in fleet()["joins"] if j["step"] == "asked"), None))
    if not join: say(log()); say(sh("docker", "exec", "core", "tail", "-n", "5", "core.log")[:2000]); return
    say("the page is told:", json.dumps(join)); chars = join["characters"]
    want("the machine shows the same characters", chars in log())
    sh("docker", "exec", "build-box", "pkill", "-INT", "crewlet"); time.sleep(1); want("Ctrl+C ends it", "ended" in log(), log().split("\n")[-1]); first = log()
    starts("build-box", "cd crewlet && " + line, "join.log", env); until("run again it is the same machine", 20, lambda: chars in log())
    starts("stranger", "mkdir s && cd s && " + line, "join.log", env); until("another machine with the line is refused", 30, lambda: "ended" in log("stranger", "s/join.log")); say("it says:", log("stranger", "s/join.log"))
    want("and nothing of it is left but its key", set(sh("docker", "exec", "stranger", "ls", "s").split()) <= {"join.key", "join.log"}, sh("docker", "exec", "stranger", "ls", "s"))
    st, no = ask("POST", "/fleet/joins/%s/approve" % join["id"], {"node": "core-1"}); want("not under the name of a node", st == 409, json.dumps(no)[:400])
    st, yes = ask("POST", "/fleet/joins/%s/approve" % join["id"], {"node": "agents-1"}); want("it is let in", st == 200, json.dumps(yes)[:300])
    until("the command ends", 30, lambda: "ended" in log()); said = log(); say("it said:\n" + said); want("with status 0", "ended 0" in said)
    say("its directory:\n" + sh("docker", "exec", "build-box", "ls", "-la", "crewlet")); say("its settings:\n" + hide(sh("docker", "exec", "build-box", "cat", "crewlet/crewlet.yaml")))
    want("only its user reads them", "-rw-------" in sh("docker", "exec", "build-box", "ls", "-l", "crewlet/crewlet.yaml"))
    say("validate:", sh("docker", "exec", "build-box", "crewlet", "validate", "crewlet/crewlet.yaml", "-tier", "bootstrap")[:600])
    start = re.search(r"Start it with: (.*)", said).group(1)
    starts("build-box", start + " -log-format json", "node.log", env)
    n = until("it is a node", 60, lambda: node("agents-1")); nodelog = lambda: sh("docker", "exec", "build-box", "cat", "node.log")
    if not n: say(nodelog()[-3000:]); return
    say("now:", brief(n)); until("and no longer one that joins", 20, lambda: not fleet()["joins"])
    time.sleep(8); f = fleet(); say("no server for:", json.dumps(f.get("unplaceable"))[:700])
    subprocess.run(["docker", "exec", "-i", "-u", "root", "build-box", "sh", "-c", "cat > /usr/local/bin/claude && chmod 755 /usr/local/bin/claude"], input=open("/tmp/c/standin").read(), text=True)
    got = until("with the harness there, the agent comes", 90, lambda: (node("agents-1") or {}).get("seats") == 1 and not fleet().get("unplaceable"))
    say("now:", brief(node("agents-1") or {})); f = fleet(); say("no server for:", json.dumps(f.get("unplaceable"))[:700])
    say("storing the key:", ask("PUT", "/secrets/MODEL_KEY", raw=b"sk-ant-trial")[0])
    got = got or until("with the key stored, the agent comes", 90, lambda: (node("agents-1") or {}).get("seats") == 1 and not fleet().get("unplaceable"))
    sh("docker", "exec", "build-box", "pkill", "-TERM", "crewlet"); until("it ends when told", 60, lambda: "ended" in nodelog().split("\n")[-1]); say(nodelog().split("\n")[-1])
    until("the company sees it go", 60, lambda: node("agents-1") is None)
    starts("build-box", start + " -log-format json", "node2.log", env); until("started again it is there", 60, lambda: node("agents-1")); until("with its agent", 90, lambda: (node("agents-1") or {}).get("seats") == 1 and not fleet().get("unplaceable"))
    st, ev = ask("GET", "/events?limit=400"); rows = ev if isinstance(ev, list) else ev.get("events", [])
    for e in rows:
        if "join" in json.dumps(e.get("type") or e.get("event_type") or ""): say("on record:", json.dumps({k: v for k, v in e.items() if k in ("summary", "type", "event_type", "actor")})[:300])
    for b, l in (("core", "core.log"), ("build-box", "node.log"), ("build-box", "node2.log")):
        for r in sh("docker", "exec", b, "cat", l).split("\n"):
            try: d = json.loads(r)
            except ValueError: continue
            if d.get("level") in ("WARN", "ERROR"): say(b, d["level"], json.dumps({k: v for k, v in d.items() if k not in ("time", "level")})[:330])
    for b in ("core", "build-box", "stranger", "front", "broker"): sh("docker", "rm", "-f", b)
for k in sys.argv[1:]: trial({"http": "over plain http", "https": "over https, through a proxy", "nats": "a company on a broker of its own"}[k], k)
print("BAD: %s" % bad if bad else "all as wanted"); sys.exit(bool(bad))
W
python3 /tmp/c/trial.py https; E=$?; date +%T; echo "exit $E"; exit $E
