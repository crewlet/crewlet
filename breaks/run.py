"""run.py LIST I/N: every Nth break of LIST from the Ith, in place, each expected to turn its test red; the tests unbroken first."""
import importlib, os, re, subprocess, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

def go(test, pkg):
    r = subprocess.run(["go", "test", "-vet=off", "-count=1", "-timeout", "300s", "-v", "-run", f"^({test})$", pkg], capture_output=True, text=True)
    return r.returncode, r.stdout + r.stderr

def broken(name, file, old, new, pkg, test):
    text = after = open(file).read()
    for o, n in zip(old, new) if isinstance(old, tuple) else [(old, new)]:  # a tuple is one break in several places of its file
        if after.count(o) != 1: return f"NOT APPLIED  {name}: {after.count(o)} places"
        after = after.replace(o, n)
    open(file, "w").write(after)
    try: status, said = go(test, pkg)
    finally: open(file, "w").write(text)
    if status == 0: return f"GREEN (weak) {name}  ({test})"
    if "build failed" in said or "setup failed" in said or "--- FAIL: " not in said: return f"NO TEST RAN  {name}: {said[-700:]}"
    # WHAT THE FAILING TEST SAID LAST, as a failing step stops there; its deepest failing case names the step.
    before = said[:re.search(r"^\s*--- FAIL: ", said, re.M).start()]
    last = ([l.strip() for l in before.splitlines() if re.search(r"^\s+\w+\.go:\d+: ", l) and "logsink" not in l] or [""])[-1]
    failed = sorted(set(re.findall(r"^\s*--- FAIL: (\S+)", said, re.M)), key=lambda n: (-n.count("/"), n))
    return f"red          {name} [{', '.join(failed)[:160]}]: {last[:200]}"

at, of = map(int, sys.argv[2].split("/"))
every = importlib.import_module(sys.argv[1]).BREAKS
if only := os.environ.get("ONLY", "").split():  # the breaks named alone, in place of all
    assert not set(only) - {b[0] for b in every}, set(only) - {b[0] for b in every}
    every = [b for b in every if b[0] in only]
if pkgs := os.environ.get("PKGS", "").split():  # the breaks of these packages, or with a leading ! of every other
    every = [b for b in every if (b[4] in [p.lstrip("!") for p in pkgs]) != pkgs[0].startswith("!")]
if tests := os.environ.get("TESTS", "").split():  # the breaks that one of these tests is to catch
    every = [b for b in every if set(b[5].split("|")) & set(tests)]
mine, bad = every[at::of], 0
for pkg in sorted({b[4] for b in mine}):
    tests = sorted({t for b in mine if b[4] == pkg for t in b[5].split("|")})
    status, said = go("|".join(tests), pkg)
    ran = len(re.findall(r"^--- PASS", said, re.M))
    if status != 0:  # what failed first, never the end of what an engine logged
        why = [l.strip()[:300] for l in said.splitlines() if re.search(r"^\s*--- FAIL: |^panic|DATA RACE|\.go:\d+:\d+: ", l) or re.search(r"^\s*\S+_test\.go:\d+:", l)]
        print("\n".join(why[:40]))
    print(f"unbroken     {pkg}: {'pass' if status == 0 else 'FAIL'}, {ran} of {len(tests)} tests", flush=True)
    bad += status != 0 or ran != len(tests)
for b in mine:
    line = broken(*b); print(line, flush=True); bad += not line.startswith("red ")
print(f"breaks {len(mine)} not red {bad}"); sys.exit(bad != 0)
