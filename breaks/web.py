"""web.py LIST [I/N]: every break of LIST, or the Ith of N parts of them, in the dashboard's source, in place, each expected to turn its named test red; the tests unbroken first."""
import importlib, os, re, subprocess, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

def vitest(file, title):
    r = subprocess.run(["npx", "--no-install", "vitest", "run", file, "-t", title], cwd="dashboard", capture_output=True, text=True)
    said = re.sub(r"\x1b\[[0-9;]*m", "", r.stdout + r.stderr)
    ran = re.search(r"Tests +(?:(\d+) failed)?(?: \| )?(?:(\d+) passed)?", said)
    return r.returncode, said, (int(ran.group(1) or 0), int(ran.group(2) or 0)) if ran else (0, 0)

part, parts = map(int, (sys.argv[2] if len(sys.argv) > 2 else "0/1").split("/"))
breaks, bad = importlib.import_module(sys.argv[1]).BREAKS[part::parts], 0
for file, title in sorted({(b[4], b[5]) for b in breaks}):
    status, said, (failed, passed) = vitest(file, title)
    print(f"unbroken     {file} {title!r}: {'pass' if status == 0 else 'FAIL ' + said[-1500:]}, {passed} ran", flush=True)
    bad += status != 0 or passed != 1
for name, file, old, new, test, title in breaks:
    text = open(file).read()
    if text.count(old) != 1: print(f"NOT APPLIED  {name}: {text.count(old)} places", flush=True); bad += 1; continue
    open(file, "w").write(text.replace(old, new))
    try: status, said, (failed, passed) = vitest(test, title)
    finally: open(file, "w").write(text)
    why = next((l.strip() for l in said.splitlines() if "Error:" in l), "")[:200]
    line = f"red          {name}: {why}" if status and failed else f"GREEN (weak) {name} ({title})" if not status else f"NO TEST RAN  {name}: {said[-700:]}"
    print(line, flush=True); bad += not line.startswith("red ")
print(f"breaks {len(breaks)} not red {bad}"); sys.exit(bad != 0)
