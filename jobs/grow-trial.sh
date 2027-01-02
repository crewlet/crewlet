set -u
mkdir -p /tmp/c; date +%T; CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/crewlet/crewlet/internal/version.value=v0.9.1" -o /tmp/c/crewlet ./cmd/crewlet || exit 1
date +%T; df -h /tmp | tail -n 1; free -g | sed -n 2p
cat > /tmp/c/trial.py <<'W'
import base64, difflib, glob, json, os, re, signal, subprocess, sys, threading, time, urllib.request, urllib.error, uuid, hashlib
TOKEN, bad, C, CORE = "trial-token-long-enough-for-a-node", [], "/tmp/c/", "http://10.77.0.1:8000"
os.environ.update(CREWLET_API_TOKEN=TOKEN)
def sh(*a, **k):
    r = subprocess.run(a, capture_output=True, text=True, **k); return (r.stdout + r.stderr).strip()
def hide(t): return re.sub(r'(material: |token: )"?[A-Za-z0-9+/=_-]{16,}"?', r'\1<hidden>', re.sub(r"\b([0-9a-z]{8})-[0-9a-z]{26}\b", r"\1-<secret>", t))
def say(*a): print("   ", hide(" ".join(str(x) for x in a)), flush=True)
def want(what, ok, more=""):
    print("  %s %s %s" % ("ok  " if ok else "BAD ", what, more), flush=True)
    if not ok: bad.append(what)
    return ok
def until(what, secs, f):
    t0, why = time.time(), ""
    while time.time() - t0 < secs:
        try: got = f()
        except Exception as e: got, why = None, repr(e)[:200]
        if got: want(what, True, "after %.1f s" % (time.time() - t0)); return got
        time.sleep(0.5)
    want(what, False, "not within %d s %s" % (secs, why)); return None
IN = lambda ns: ["sudo", "ip", "netns", "exec", ns, "sudo", "-E", "-u", os.environ["USER"], "env", "PATH=" + os.environ["PATH"], "HOME=" + os.environ["HOME"]]
for i, ns in enumerate("abcd", 1):
    sh("sudo", "ip", "netns", "add", ns); sh("sudo", "ip", "link", "add", "v" + ns, "type", "veth", "peer", "name", "eth0", "netns", ns)
    if i == 1: sh("sudo", "ip", "link", "add", "br0", "type", "bridge"); sh("sudo", "ip", "addr", "add", "10.77.0.254/24", "dev", "br0"); sh("sudo", "ip", "link", "set", "br0", "up")
    sh("sudo", "ip", "link", "set", "v" + ns, "master", "br0", "up")
    for c in (["addr", "add", "10.77.0.%d/24" % i, "dev", "eth0"], ["link", "set", "eth0", "up"], ["link", "set", "lo", "up"]): r = sh("sudo", "ip", "-n", ns, *c); r and say(r)
sh("sudo", "iptables", "-I", "FORWARD", "-i", "br0", "-j", "ACCEPT")
def op():
    x = int.from_bytes(os.urandom(10), "big"); return str(uuid.UUID(int=(int(time.time() * 1000) << 80) | (7 << 76) | ((x >> 64 & 0xfff) << 64) | (2 << 62) | (x & ((1 << 62) - 1))))
def sha(ns=None, port=8000):
    """The file's own sum, as the core or the server in ns gives it."""
    r = subprocess.run([*(IN(ns) if ns else []), "curl", "-s", "-m", "30", "-H", "Authorization: Bearer " + TOKEN, ("http://127.0.0.1:%d" % port if ns else CORE) + "/worklet/files/%s/big.bin" % key], capture_output=True); return hashlib.sha256(r.stdout).hexdigest()
def ask(method, path, body=None, raw=None, ns=None, port=8000):
    """Of the core over the network, or in the namespace ns at loopback."""
    data = raw if raw is not None else json.dumps(body).encode() if body is not None else None
    head = {"Authorization": "Bearer " + TOKEN, "Content-Type": "application/json", "Idempotency-Key": op(), "Origin": CORE}
    if ns:
        r = subprocess.run([*IN(ns), "curl", "-s", "-m", "20", "-X", method, *(x for k, v in head.items() for x in ("-H", k + ": " + v)), *(["--data-binary", "@-"] if data else []), "-w", "\n%{http_code}", "http://127.0.0.1:%d%s" % (port, path)], input=data, capture_output=True)
        t, _, code = r.stdout.decode(errors="replace").rpartition("\n"); code = int(code or 0)
    else:
        try:
            with urllib.request.urlopen(urllib.request.Request(CORE + path, data=data, method=method, headers=head), timeout=20) as r: code, t = r.status, r.read().decode(errors="replace")
        except urllib.error.HTTPError as e: code, t = e.code, e.read().decode(errors="replace")
        except (urllib.error.URLError, OSError) as e: code, t = 0, repr(e)
    try: return code, json.loads(t or "null")
    except ValueError: return code, t[:300]
def fleet(**k): return ask("GET", "/fleet", **k)[1]
def node(id, **k): return next((n for n in fleet(**k)["nodes"] if n["id"] == id), None)
procs = {}
def runs(ns, dir, *more):
    procs[ns] = subprocess.Popen([*IN(ns), C + "crewlet", "run", "-config", "crewlet.yaml", "-log-format", "json", *more], cwd=C + dir, stdout=open(C + dir + ".log", "a"), stderr=subprocess.STDOUT, env={**os.environ, "MODEL_KEY": "sk-ant-trial"}, start_new_session=True)
def ends(ns, sig="KILL"): sh("sudo", "ip", "netns", "exec", ns, "true"); pids = sh("sudo", "ip", "netns", "pids", ns).split(); pids and sh("sudo", "kill", "-" + sig, *pids); procs[ns].wait(60)
for d in ("a", "b", "c", "d"): os.makedirs(C + d)
open(C + "a/crewlet.yaml", "w").write("""# the first server of the company
node: {id: core-1}
store: {path: /tmp/c/a/acme.db}
stream: {store_dir: /tmp/c/a/stream} # its logs
api:
  host: 0.0.0.0
  port: 8000
  external_url: %s
  auth: {admin: serve, tokens: [{id: founder, token: %s, grants: [admin]}]}
secrets: {active_key_id: k1, keys: [{id: k1, material: "%s"}]}
""" % (CORE, TOKEN, base64.b64encode(os.urandom(32)).decode()))
open(C + "a/company.yaml", "w").write("""name: Trial
mission: See a company grow
providers:
  llm:
    default: {model: sonnet, auth: {mode: api-key, api_key: "${MODEL_KEY}"}}
  sandbox:
    local: {state_dir: /tmp/c/boxes}
    default_run_in: direct
roles:
  - {name: Founder, handle: founder, kind: human, manages: [swe]}
units:
  - name: Engineering
    type: team
    lead: swe
    project: "ENG"
    roles:
      - {name: SWE, handle: swe, goal: Build, backstory: Builds}
""")
os.makedirs(C + "bin"); open(C + "bin/claude", "w").write("#!/bin/sh\necho '2.9.0 (Claude Code)'\n"); os.chmod(C + "bin/claude", 0o755); os.environ["PATH"] = C + "bin:" + os.environ["PATH"]
runs("a", "a", "-company", "company.yaml"); t0 = time.time()
if not until("the company runs", 90, lambda: ask("GET", "/ready")[0] == 200): say(sh("tail", "-n", "8", C + "a.log")[:3000]); sys.exit(1)
say("secret:", ask("PUT", "/secrets/MODEL_KEY", raw=b"sk-ant-trial")[0])
projects = ask("GET", "/worklet/projects")[1]; say("projects:", json.dumps(projects)[:200])
key = until("the company has a project", 30, lambda: next(iter([p["key"] for p in (ask("GET", "/worklet/projects")[1] or {}).get("projects", [])]), None)) or "ENG"
def files(title, **k):
    st, r = ask("POST", "/operator/act/create_work_item", {"args": {"title": title, "project": key}}, **k); say("a task:", st, json.dumps(r)[:260]); return st == 200
def sees(title, **k): return title in json.dumps(ask("GET", "/worklet/items?project=" + key, **k)[1])
written = want("a task is written", files("Written on one server")); big = os.urandom(6 << 20); whole = hashlib.sha256(big).hexdigest()
say("a file:", *(str(x)[:160] for x in ask("PUT", "/worklet/files/%s/big.bin" % key, raw=big))); want("a file is written", sha() == whole)
for ns in "bcd":
    st, made = ask("POST", "/fleet/joins"); code = made["code"]
    j = subprocess.Popen([*IN(ns), C + "crewlet", "join", CORE, code, "-dir", C + ns], stdout=open(C + ns + ".join", "w"), stderr=subprocess.STDOUT)
    it = until("server %s asks to join" % ns, 60, lambda: next((x for x in fleet()["joins"] if x["step"] == "asked"), None))
    if not it: say(open(C + ns + ".join").read()[-1500:]); sys.exit(1)
    ask("POST", "/fleet/joins/%s/approve" % it["id"], {"node": "agents-" + ns}); j.wait(60); runs(ns, ns)
for ns in "bcd": until("agents-%s is a node" % ns, 90, lambda: node("agents-" + ns))
def cli(*a, secs=400):
    r = subprocess.run([C + "crewlet", "fleet", *a, "-api", CORE], capture_output=True, text=True, timeout=secs, env={**os.environ, "CREWLET_API_TOKEN": TOKEN}, cwd="/"); print("$ crewlet fleet " + " ".join(a) + "   -> %d\n%s" % (r.returncode, hide(r.stdout + r.stderr)), flush=True); return r
settings = {ns: open(C + ns + "/crewlet.yaml").read() for ns in "abcd"}
print("=== the look, with a port shut", flush=True)
fw = ["sudo", "ip", "netns", "exec", "c", "iptables"]; say(sh(*fw, "-I", "INPUT", "-p", "tcp", "--dport", "6222", "-j", "DROP"))
t0 = time.time(); r = cli("grow", "agents-b", "agents-c"); want("a shut port is named, and nothing begins", r.returncode != 0 and "agents-c" in r.stdout and "6222" in r.stdout, "in %.1f s" % (time.time() - t0))
r = cli("grow", "agents-b", "agents-c", "-confirm", "core-1"); want("nor where it is confirmed", r.returncode != 0 and fleet()["growth"] is None)
say(sh(*fw, "-F", "INPUT"))
print("=== the look", flush=True)
r = cli("grow", "agents-b", "agents-c"); want("nothing is in the way", r.returncode == 0)
seen, stop = [], threading.Event()
def watch():
    last, t0 = None, time.time()
    while not stop.is_set():
        try: st, body = ask("GET", "/fleet"); now = "%s %s" % (st, body.get("detail", "") if st != 200 else ((body.get("growth") or {}).get("step"), (body.get("growth") or {}).get("waits"), sorted(n["id"] for n in body["nodes"] if "data" in n["roles"])))
        except Exception as e: now = "no answer"
        if now != last: seen.append((time.time(), now)); print("      %6.1f s  %s" % (time.time() - t0, hide(now)[:220]), flush=True); last = now
        time.sleep(0.2)
w = threading.Thread(target=watch); w.start()
print("=== it grows", flush=True); t0 = time.time()
r = cli("grow", "agents-b", "agents-c", "-confirm", "core-1", "-wait", secs=900); want("the company has grown", r.returncode == 0, "in %.1f s" % (time.time() - t0))
until("all three keep the data, and the fourth is there too", 120, lambda: sorted(n["id"] for n in fleet()["nodes"] if "data" in n["roles"]) == ["agents-b", "agents-c", "core-1"] and node("agents-d")); stop.set(); w.join()
down = [t for t, s in seen if not s.startswith("200")]; up = [t for t, s in seen if s.startswith("200") and down and t > down[0]]
if down and up: say("the company's address answered nothing else for %.1f s" % (up[-1] - down[0]))
cli("growth"); cli("broker")
for n in fleet()["nodes"]: say(json.dumps({k: n.get(k) for k in ("id", "roles", "broker", "seats", "posture") if k in n}))
def ready(ns):
    port = int(re.search(r"^  port: (\d+)", open(C + ns + "/crewlet.yaml").read().split("\napi:")[1], re.M).group(1)); return ask("GET", "/ready", ns=ns, port=port)[0], port
for ns in "bc": say("its own address says", ready(ns))
pb = ready("b")[1]
want("the task is there", not written or sees("Written on one server")); want("and on the second", not written or sees("Written on one server", ns="b", port=pb))
want("and the file, whole", sha() == whole); want("and from the second", sha("b", pb) == whole)
for ns in "abcd":
    now = open(C + ns + "/crewlet.yaml").read(); print("--- what changed in the settings of %s\n%s" % (ns, hide("\n".join(l for l in difflib.unified_diff(settings[ns].splitlines(), now.splitlines(), lineterm="", n=0)))), flush=True)
    say("beside them:", " ".join(sorted(os.path.basename(p) for p in glob.glob(C + ns + "/*") + glob.glob(C + ns + "/.*"))))
want("the fourth's settings are as they were", open(C + "d/crewlet.yaml").read() == settings["d"])
print("=== the first server is gone", flush=True); ends("a"); t0 = time.time()
if until("the second writes without it", 120, lambda: files("Written without the first", ns="b", port=pb)):
    until("and the third has that", 30, lambda: sees("Written without the first", ns="c", port=ready("c")[1]))
say("the fourth:", ready("d"))
runs("a", "a"); until("the first is back", 120, lambda: ask("GET", "/ready")[0] == 200); until("and has what was written without it", 60, lambda: sees("Written without the first"))
until("the fourth is a node still", 60, lambda: node("agents-d"))
print("=== and once more, where nothing can be done", flush=True); r = cli("grow", "agents-d", "agents-b"); want("a company on three doesn't grow", r.returncode != 0)
for ns in "abcd": ends(ns, "TERM")
for ns in "abcd":
    for r in open(C + ns + ".log"):
        try: d = json.loads(r)
        except ValueError: continue
        if "fleet_growth" in str(d.get("msg")) or d.get("level") == "ERROR": say(ns, str(d.get("time"))[11:19], d["level"], json.dumps({k: v for k, v in d.items() if k not in ("time", "level")})[:330])
print("BAD: %s" % bad if bad else "all as wanted"); sys.exit(bool(bad))
W
timeout 2000 python3 /tmp/c/trial.py; E=$?; date +%T; echo "exit $E"; [ $E = 0 ] || for n in a b c; do echo "== the end of $n"; tail -n 12 /tmp/c/$n.log | cut -c1-600 | sed -E 's/[A-Za-z0-9+\/=]{40,}/<long>/g'; done; exit $E
