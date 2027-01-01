"""one.py LIST I/N: run.py's work with ONE build a test package: every break goes into the tree at once, each behind CREWLET_MUT (mutswitch.go),
the tests run once with none on, and then each break's with its own. One that is no change of functions' bodies alone runs the old way."""
import importlib, json, os, re, shutil, subprocess, sys, time
HERE = os.path.dirname(os.path.abspath(__file__)); sys.path.insert(0, HERE)
T0, W = time.time(), "/tmp/one"; os.makedirs(W, exist_ok=True)
shutil.copy(os.path.join(HERE, "mutswitch.go.txt"), W + "/mutswitch.go")


def apply(text, old, new):
    for o, n in zip(old, new) if isinstance(old, tuple) else [(old, new)]:
        if text.count(o) != 1: return None
        text = text.replace(o, n)
    return text


def verdict(name, status, said, test):
    if status == 0:
        deep = min(t.count("/") for t in test.split("|"))  # A test whose named case doesn't exist passes too.
        ran = any(n.count("/") >= deep for n in re.findall(r"^\s*--- PASS: (\S+)", said, re.M))
        return f"GREEN (weak) {name}  ({test})" if ran else f"NO TEST RAN  {name}: it ran nothing"
    if m := re.search(r"panic: test timed out after (\S+)\n\s*running tests:\n((?:\s+\S+ \(\S+\)\n)+)", said): return f"red (hung)   {name} [{' '.join(m[2].split())[:160]}]: after {m[1]}"
    if "build failed" in said or "setup failed" in said: return f"NO TEST RAN  {name}: {said[-700:]}"
    if "--- FAIL: " not in said:
        if m := re.search(r"^(?:panic|fatal error): .*", said, re.M): return f"red (crash)  {name}: {m[0][:200]}"
        return f"NO TEST RAN  {name}: {said[-700:]}"
    before = said[:re.search(r"^\s*--- FAIL: ", said, re.M).start()]
    last = ([l.strip() for l in before.splitlines() if re.search(r"^\s+\w+\.go:\d+: ", l) and "logsink" not in l] or [""])[-1]
    failed = sorted(set(re.findall(r"^\s*--- FAIL: (\S+)", said, re.M)), key=lambda n: (-n.count("/"), n))
    return f"red          {name} [{len(failed)}: {', '.join(failed)[:160]}]: {last[:200]}"


at, of = map(int, sys.argv[2].split("/"))
every = importlib.import_module(sys.argv[1]).BREAKS
if pkgs := os.environ.get("PKGS", "").split():
    every = [b for b in every if (b[4] in [p.lstrip("!") for p in pkgs]) != pkgs[0].startswith("!")]
if tests := os.environ.get("TESTS", "").split(): every = [b for b in every if set(b[5].split("|")) & set(tests)]
if only := os.environ.get("ONLY", "").splitlines(): every = [b for b in every if b[0] in only]
mine, bad, was = [], 0, {}
for i, (name, file, old, new, pkg, test) in enumerate(every[at::of]):
    text = was.setdefault(file, open(file).read())
    broken = apply(text, old, new)
    if broken is None or broken == text: print(f"NOT APPLIED  {name}", flush=True); bad += 1; continue
    mine.append(dict(id=f"b{i:03d}", name=name, file=file, broken=broken, pkg=pkg, test=test))


def restore():
    for file, text in was.items():
        open(file, "w").write(text)
        for switch in ("zz_mut_switch.go", "zz_mut_switch_test.go"):
            switch = os.path.join(os.path.dirname(file), switch)
            if os.path.exists(switch): os.remove(switch)


def switched(items):
    restore()
    json.dump([dict(Name=b["id"], File=b["file"], Broken=b["broken"]) for b in items], open(W + "/breaks.json", "w"))
    r = subprocess.run(["go", "run", W + "/mutswitch.go", W + "/breaks.json"], capture_output=True, text=True)
    if r.returncode: restore(); sys.exit("mutswitch: " + r.stderr[-900:])
    left = json.loads(r.stdout)
    return [b for b in items if b["id"] not in left], left


def culprit(file, line):
    for l in reversed(open(file).read().split("\n")[:line]):
        if m := re.match(r"func .*?__mut_(b\d+)\b", l): return m[1]
        if l.startswith("func "): return None


def ofrun(tests, whole=False):
    """What -test.run takes for "TestA|TestB/a case|TestC/a group/a case": every test that is named, and of those with cases only the named ones, unless whole."""
    named = [n.split("/") for n in tests.split("|")]
    levels = [sorted({n[i] for n in named if len(n) > i}) for i in range(1 if whole else max(map(len, named)))]
    return "/".join("^(" + "|".join(l) + ")$" for l in levels)


def test(binary, pkg, pattern, on, limit):
    env = {k: v for k, v in os.environ.items() if k != "CREWLET_MUT"}
    if on: env["CREWLET_MUT"] = on
    r = subprocess.run([binary, "-test.count=1", "-test.paniconexit0", "-test.v", f"-test.timeout={limit}s", "-test.run", pattern], cwd=pkg, env=env,
                       capture_output=True, text=True, errors="replace")
    return r.returncode, r.stdout + r.stderr


alone = {}
try:
    items, alone = switched(mine)
    bins = {}
    for pkg in sorted({b["pkg"] for b in items}):
        binary = W + "/" + re.sub(r"\W+", "_", pkg) + ".test"
        for _ in range(8):
            r = subprocess.run(["go", "test", "-c", "-vet=off", "-gcflags=-e", "-o", binary, pkg], capture_output=True, text=True)
            if r.returncode == 0: bins[pkg] = binary; break
            said = r.stdout + r.stderr
            places = {(f, int(l)) for f, l in re.findall(r"^([\w./-]+\.go):(\d+):", said, re.M) if os.path.exists(f)}
            names = {culprit(f, l) for f, l in places} - {None}
            gone = [b for b in items if b["id"] in names]
            for b in gone:
                why = next(l for l in said.splitlines() if (m := re.match(r"([\w./-]+\.go):(\d+):", l)) and culprit(m[1], int(m[2])) == b["id"])
                print(f"NO TEST RAN  {b['name']}: its copy doesn't build: {why[:200]}", flush=True); bad += 1
            if not gone: print(said[-1500:], flush=True); break
            items = [b for b in items if b not in gone]; mine = [b for b in mine if b not in gone]
            items, left = switched(items); alone.update(left)
        print(f"[{time.time() - T0:4.0f}s] {pkg}: {'built' if pkg in bins else 'NOT BUILT'}", flush=True); bad += pkg not in bins
    for pkg, binary in bins.items():
        here = [b for b in items if b["pkg"] == pkg]
        patterns = sorted({t.split("/")[0] for b in here for t in b["test"].split("|")})
        status, said = test(binary, pkg, ofrun("|".join(patterns), True), None, 600)
        ran = len(re.findall(r"^--- PASS", said, re.M))
        if status:
            print("\n".join([l.strip()[:300] for l in said.splitlines() if re.search(r"^\s*--- FAIL: |^panic|\S+_test\.go:\d+:", l)][:40]))
        print(f"unbroken     {pkg}: {'pass' if status == 0 else 'FAIL'}, {ran} of {len(patterns)} tests [{time.time() - T0:.0f}s]", flush=True)
        bad += status != 0 or ran != len(patterns)
        for b in here:
            line = verdict(b["name"], *test(binary, pkg, ofrun(b["test"]), b["id"], 300 if "e2e" in pkg else 100), b["test"])
            print(line, flush=True); bad += not line.startswith("red ")
finally:
    restore()
for b in [b for b in mine if b["id"] in alone]:
    open(b["file"], "w").write(b["broken"])
    try: r = subprocess.run(["go", "test", "-vet=off", "-count=1", "-timeout", "100s", "-v", "-run", ofrun(b["test"]), b["pkg"]], capture_output=True, text=True, errors="replace")
    finally: open(b["file"], "w").write(was[b["file"]])
    line = verdict(b["name"], r.returncode, r.stdout + r.stderr, b["test"])
    print(line, flush=True); bad += not line.startswith("red ")
print(f"breaks {len(every[at::of])} not red {bad} [{time.time() - T0:.0f}s]"); sys.exit(bad != 0)
