set -u
sudo chmod 666 /dev/kvm; (sudo apt-get update -q; sudo apt-get install -qy qemu-system-x86 qemu-utils cloud-image-utils) > /tmp/apt.log 2>&1 || { tail -n 5 /tmp/apt.log; exit 1; }
mkdir -p /tmp/c/v1 /tmp/c/v2; date +%T
for v in 1 2; do
  go run ./scripts/notehelper -out /tmp/c/v$v -digest-file /tmp/c/digest$v || exit 1
  CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/crewlet/crewlet/internal/notehelper/helpersource.digest=$(cat /tmp/c/digest$v) -X github.com/crewlet/crewlet/internal/version.value=v0.9.$v" -o /tmp/c/v$v/crewlet ./cmd/crewlet || exit 1
done
date +%T; ls -la /tmp/c/v1; df -h /tmp | tail -n 1; free -g | sed -n 2p
cat > /tmp/c/trial.py <<'W'
import base64, json, os, re, signal, subprocess, sys, time, urllib.request, urllib.error
TOKEN, bad, C = "trial-token-long-enough-for-a-node", [], "/tmp/c/"
def sh(*a, **k):
    r = subprocess.run(a, capture_output=True, text=True, **k); return (r.stdout + r.stderr).strip()
def say(*a): print("   ", *a, flush=True)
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
def hide(t): return re.sub(r'(material: |token: )"?[A-Za-z0-9+/=_-]{16,}"?', r'\1<hidden>', re.sub(r"\b([0-9a-z]{8})-[0-9a-z]{26}\b", r"\1-<secret>", t))
def ask(method, path, body=None, raw=None):
    data = raw if raw is not None else json.dumps(body).encode() if body is not None else None
    q = urllib.request.Request("http://127.0.0.1:8000" + path, data=data, method=method, headers={"Authorization": "Bearer " + TOKEN, "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(q, timeout=15) as r: return r.status, json.loads(r.read() or b"null")
    except urllib.error.HTTPError as e:
        t = e.read().decode(errors="replace")
        try: return e.code, json.loads(t)
        except ValueError: return e.code, t[:300]
def fleet(): return ask("GET", "/fleet")[1]
def node(id): return next((n for n in fleet()["nodes"] if n["id"] == id), None)
def brief(n): return json.dumps({k: n.get(k) for k in ("id", "roles", "seats", "lacks", "version") if k in n})[:500]
core = None
def company(version, ext):
    global core
    if core: core.send_signal(signal.SIGTERM); core.wait(120)
    os.makedirs(C + "home", exist_ok=True); key = C + "key"
    if not os.path.exists(key): open(key, "w").write(base64.b64encode(os.urandom(32)).decode())
    open(C + "home/crewlet.yaml", "w").write("""node: {id: core-1}
store: {path: /tmp/c/home/acme.db}
stream: {store_dir: /tmp/c/home/stream}
api:
  host: 0.0.0.0
  port: 8000
  external_url: %s
  auth: {admin: serve, tokens: [{id: founder, token: %s, grants: [admin]}]}
secrets: {active_key_id: k1, keys: [{id: k1, material: "%s"}]}
""" % (ext, TOKEN, open(key).read()))
    open(C + "home/company.yaml", "w").write("""name: Trial
mission: See a server join
providers:
  llm:
    default: {model: sonnet, auth: {mode: api-key, api_key: "${MODEL_KEY}"}}
  sandbox:
    local: {state_dir: /tmp/c/home/boxes}
    default_run_in: direct
roles:
  - {name: Founder, handle: founder, kind: human, manages: [swe]}
  - {name: SWE, handle: swe, goal: Build, backstory: Builds}
""")
    core = subprocess.Popen([C + version + "/crewlet", "run", "-config", "crewlet.yaml", "-company", "company.yaml", "-log-format", "json"], cwd=C + "home", stdout=open(C + "core.log", "a"), stderr=subprocess.STDOUT, env={**os.environ, "MODEL_KEY": "sk-ant-trial"})
    return until("the company runs " + version, 90, lambda: ask("GET", "/ready")[0] == 200)
OPTS = ["-i", C + "id", "-p", "2222", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=5", "-o", "BatchMode=yes"]
def on(who, command, secs=60):
    try: return sh("ssh", *OPTS, who + "@127.0.0.1", command, timeout=secs)
    except subprocess.TimeoutExpired: return "TIMED OUT"
STANDIN = "#!/bin/sh\necho '2.9.0 (Claude Code)'\n"
def machine(name, image, userdata, root, mib=8192):
    """A new machine of that image, which runs userdata as a provider's would; what the provider itself sets up is in vendor data."""
    sh("qemu-img", "create", "-q", "-f", "qcow2", "-b", image, "-F", "qcow2", C + name + ".qcow2", "20G")
    pub, ca = open(C + "id.pub").read().strip(), "ca_certs:\n  trusted:\n    - |\n" + "".join("      " + l + "\n" for l in root.splitlines()) if root else ""
    open(C + "vendor", "w").write("#cloud-config\nusers:\n  - name: ada\n    shell: /bin/bash\n    ssh_authorized_keys: ['%s']\n  - name: boss\n    shell: /bin/bash\n    sudo: 'ALL=(ALL) NOPASSWD:ALL'\n    ssh_authorized_keys: ['%s']\nbootcmd:\n  - grep -q crewlet.test /etc/hosts || echo '10.0.2.2 crewlet.test' >> /etc/hosts\n%s" % (pub, pub, ca))
    open(C + "user", "w").write(userdata); open(C + "meta", "w").write("instance-id: %s\nlocal-hostname: %s\n" % (name, name))
    r = sh("cloud-localds", "-V", C + "vendor", C + name + ".seed", C + "user", C + "meta"); r and say(r)
    return subprocess.Popen(["qemu-system-x86_64", "-enable-kvm", "-cpu", "host", "-smp", "2", "-m", str(mib), "-display", "none", "-serial", "file:" + C + name + ".console", "-drive", "file=%s,if=virtio" % (C + name + ".qcow2"), "-drive", "file=%s,if=virtio,format=raw" % (C + name + ".seed"), "-nic", "user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:2222-:22"], stdout=subprocess.DEVNULL, stderr=open(C + name + ".qemu", "w"))
def line():
    st, made = ask("POST", "/fleet/joins"); want("a line is made", st == 201 and made.get("installs") == "x86_64", str(st)); say("the line:", hide(made["command"])); [say("warning:", w) for w in made["warnings"]]
    return made["command"]
def asked(secs, more):
    j = until("it asks to join", secs, lambda: next((j for j in fleet()["joins"] if j["step"] == "asked"), None))
    if not j: say(hide(more())[-4000:])
    return j
def lets(j, id): st, yes = ask("POST", "/fleet/joins/%s/approve" % j["id"], {"node": id}); want("it is let in", st == 200, "" if st == 200 else json.dumps(yes)[:300])
def rebooted(id, how):
    was = on("boss", "cat /proc/sys/kernel/random/boot_id"); on("boss", "sudo systemd-run --on-active=1 systemctl reboot"); 
    until("the company sees it go", 90, lambda: node(id) is None)
    until("the machine is back", 180, lambda: (lambda b: len(b) == 36 and b != was)(on("boss", "cat /proc/sys/kernel/random/boot_id")))
    if not until("and is a node again " + how, 90, lambda: (node(id) or {}).get("seats") == 1): say(on("boss", "sudo journalctl -b -n 60 --no-pager | tail -n 60")[-4000:])
def trial(name, image, ext, root):
    if not company("v1", ext): say(sh("tail", "-n", "8", C + "core.log")[:3000]); return
    ask("PUT", "/secrets/MODEL_KEY", raw=b"sk-ant-trial")
    if name == "debian":
        print("=== a machine that is too small", flush=True)
        vm, code = machine("small", image, "#!/bin/sh\n%s\n" % line(), root, 3072), fleet()["joins"][0]["id"]
        con = lambda: open(C + "small.console", errors="replace").read()
        until("it says how much it takes", 240, lambda: "this company's agents need" in con().lower()); say(hide("\n".join(l for l in con().splitlines() if "agents need" in l.lower() or "crewlet:" in l))[-1200:])
        j = next((j for j in fleet()["joins"] if j["id"] == code), {}); want("nobody is asked to let it in", j.get("step") == "open" and "machine" not in j, json.dumps(j)[:300])
        say("on it:", on("boss", "sudo ls -la /var/lib/crewlet /etc/systemd/system/crewlet.service")[:600]); vm.kill(); vm.wait(); ask("DELETE", "/fleet/joins/" + code)
    print("=== %s, in a provider's start-up script" % name, flush=True)
    vm = machine(name + "-root", image, "#!/bin/sh\ncat > /usr/local/bin/claude <<'E'\n%sE\nchmod 755 /usr/local/bin/claude\n%s\n" % (STANDIN, line()), root)
    con = lambda: open(C + name + "-root.console", errors="replace").read(); out = lambda: on("boss", "sudo cat /var/log/cloud-init-output.log")
    j = asked(240, lambda: con() + out())
    if j:
        say("the page is told:", hide(json.dumps(j))[:500]); want("the server's console shows the same characters", j["characters"] in con()); until("so does its own log of the script", 60, lambda: j["characters"] in out())
        lets(j, "agents-1"); got = until("it is a node, with its agent", 120, lambda: (node("agents-1") or {}).get("seats") == 1); say("now:", brief(node("agents-1") or {}))
        until("the script says that it runs", 60, lambda: "runs on this machine now" in out()); say("it said:\n" + hide(out())[-1500:])
        say("ended:", on("boss", "sudo cloud-init status --long", 90)[:600]); say("SELinux:", on("boss", "getenforce 2>/dev/null || echo none"))
        say(on("boss", "sudo ls -laZ /var/lib/crewlet /opt/crewlet /opt/crewlet/bin; sudo cat /etc/systemd/system/crewlet.service; systemctl status crewlet --no-pager -n 0")[:4000])
        runs = on("boss", "ps -eo user:20,args | grep '[c]rewlet'"); say(runs); want("nothing of it runs as root", runs and all(l.startswith("crewlet ") for l in runs.splitlines()))
        if not got: say(on("boss", "sudo journalctl -u crewlet -n 40 --no-pager; sudo ausearch -m avc -ts boot 2>/dev/null | tail -n 10")[-4000:])
        rebooted("agents-1", "by itself")
        # THE FLEET SHOWS THE KILLED ONE until its lease has run out, so the machine itself is asked whether the next one is ready.
        ready = "curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:$(sudo grep -m1 -oP '^ +port: \\K[0-9]+' /var/lib/crewlet/crewlet.yaml)/ready"
        want("its own address says that it is ready", on("boss", ready) == "200", on("boss", "sudo grep -n port: /var/lib/crewlet/crewlet.yaml")); pid = on("boss", "systemctl show crewlet -p MainPID --value")
        on("boss", "sudo pkill -KILL -u crewlet crewlet"); until("killed, it is started again", 90, lambda: on("boss", "systemctl show crewlet -p MainPID --value") not in ("0", pid) and on("boss", ready) == "200" and (node("agents-1") or {}).get("seats") == 1)
        t0 = time.time(); on("boss", "sudo systemctl stop crewlet", 200); say("a stop took %.1f s:" % (time.time() - t0), on("boss", "systemctl show crewlet -p Result -p ActiveState")); until("stopped, it is gone", 30, lambda: node("agents-1") is None)
    vm.kill(); vm.wait()
    print("=== %s, by an ordinary user" % name, flush=True)
    vm = machine(name + "-user", image, "#!/bin/sh\ntrue\n", root)
    if not until("somebody signs in", 240, lambda: on("ada", "id -un") == "ada"): say(open(C + name + "-user.console", errors="replace").read()[-3000:]); vm.kill(); return
    on("boss", "cloud-init status --wait", 200); sh("ssh", *OPTS, "ada@127.0.0.1", "mkdir -p ~/.local/bin && cat > ~/.local/bin/claude && chmod 755 ~/.local/bin/claude", input=STANDIN)
    runs = lambda l: subprocess.Popen(["ssh", *OPTS, "ada@127.0.0.1", l], stdout=open(C + name + "-user.out", "w"), stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL); out = lambda: open(C + name + "-user.out").read()
    p = runs(line()); j = asked(90, out)
    if j:
        want("it shows the same characters", j["characters"] in out()); lets(j, "agents-2")
        try: p.wait(120)
        except subprocess.TimeoutExpired: p.kill()
        say("it said:\n" + hide(out()))
        if p.returncode == 1 and "loginctl enable-linger ada" in out():
            want("it ran until ada signed out, and says what an administrator does", "Crewlet runs, and stops once you sign out" in out()); say("why:", on("ada", "loginctl enable-linger ada")[:300]); say("so:", on("boss", "sudo loginctl enable-linger ada"))
            p = runs(line())
            try: p.wait(120)
            except subprocess.TimeoutExpired: p.kill()
            say("it said:\n" + hide(out()))
        want("the line ends well", p.returncode == 0, str(p.returncode))
        say("lingers:", on("boss", "ls /var/lib/systemd/linger")); until("it is a node, with its agent", 90, lambda: (node("agents-2") or {}).get("seats") == 1); say("now:", brief(node("agents-2") or {}))
        time.sleep(25); want("signed out, it is still there", bool(node("agents-2")), on("boss", "loginctl list-sessions --no-legend")[:200])
        rebooted("agents-2", "before anybody signs in")
        company("v2", ext); p = runs(line())
        try: p.wait(150)
        except subprocess.TimeoutExpired: p.kill()
        want("a new line, once the company runs another release, ends well", p.returncode == 0, str(p.returncode)); say("it said:\n" + hide(out()))
        runs2 = lambda: on("ada", "~/crewlet/bin/crewlet version; sha256sum < ~/crewlet/bin/crewlet; sha256sum < /proc/$(systemctl --user show crewlet -p MainPID --value)/exe").splitlines()
        until("and brings the server to that", 90, lambda: (lambda l: len(l) == 3 and "0.9.2" in l[0] and l[1] == l[2])(runs2())); say("now:", runs2(), brief(node("agents-2") or {}))
        until("with its agent", 90, lambda: (node("agents-2") or {}).get("seats") == 1)
        say(on("ada", "systemctl --user disable --now crewlet; rm -r ~/crewlet ~/.config/systemd/user/crewlet.service; ls -A ~ ~/.config/systemd/user", 200)); until("taken off the machine, it is gone", 60, lambda: node("agents-2") is None)
    vm.kill(); vm.wait()
name, kind = sys.argv[1], sys.argv[2]; sh("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", C + "id")
def get(url): return urllib.request.urlopen(url, timeout=60).read().decode(errors="replace")
def newest_fedora():
    top = "https://dl.fedoraproject.org/pub/fedora/linux/releases/"
    for n in sorted({int(x) for x in re.findall(r'href="(\d+)/"', get(top))}, reverse=True):
        try: page = get("%s%d/Cloud/x86_64/images/" % (top, n))
        except urllib.error.HTTPError: continue
        f = re.findall(r'href="(Fedora-Cloud-Base-Generic-[^"]*\.qcow2)"', page)
        if f: return "%s%d/Cloud/x86_64/images/%s" % (top, n, f[0])
URL = {"debian": lambda: "https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-amd64.qcow2", "ubuntu": lambda: "https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img", "fedora": newest_fedora}[name]()
say("the image:", URL); subprocess.run(["curl", "-fsSL", "--retry", "3", "-o", C + "image", URL], check=True); ext, root = "http://10.0.2.2:8000", ""
if kind == "https":
    ext = "https://crewlet.test"; open(C + "Caddyfile", "w").write("crewlet.test {\n  tls internal\n  reverse_proxy 127.0.0.1:8000\n}\n")
    sh("docker", "run", "-d", "--name", "front", "--network", "host", "-v", C + "Caddyfile:/etc/caddy/Caddyfile:ro", "caddy:2")
    root = until("the proxy has its certificate", 60, lambda: (lambda t: t if "BEGIN CERT" in t else None)(sh("docker", "exec", "front", "cat", "/data/caddy/pki/authorities/local/root.crt")))
trial(name, C + "image", ext, root)
if core: core.send_signal(signal.SIGTERM); core.wait(120)
for r in open(C + "core.log"):
    try: d = json.loads(r)
    except ValueError: continue
    if d.get("level") in ("WARN", "ERROR") or "node_join" in str(d.get("msg")): say("core", d["level"], hide(json.dumps({k: v for k, v in d.items() if k not in ("time", "level")}))[:260])
print("BAD: %s" % bad if bad else "all as wanted"); sys.exit(bool(bad))
W
python3 /tmp/c/trial.py debian https; E=$?; date +%T; echo "exit $E"; exit $E
