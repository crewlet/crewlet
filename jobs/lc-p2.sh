set -u
cat > /tmp/watch.py <<'PY'
import os, time, json
peak = 0; t0 = time.time(); last = 0
def who():
    out = []
    for p in os.listdir("/proc"):
        if not p.isdigit(): continue
        try:
            a = open(f"/proc/{p}/cmdline", "rb").read().decode(errors="replace").split("\0")
            r = int(open(f"/proc/{p}/statm").read().split()[1]) * 4 // 1024
        except Exception: continue
        if r < 300: continue
        n = os.path.basename(a[0]); w = ""
        for x in a:
            if x.endswith("vet.cfg"):
                try: w = json.load(open(x))["ImportPath"].split(" ")[0]
                except Exception: w = "?"
        if n == "compile":
            for x in a:
                if x.startswith("@"):
                    try: a = open(x[1:]).read().split("\n") + a
                    except Exception: pass
                    break
            if "-p" in a: w = a[a.index("-p") + 1] + (" +tests" if any(y.endswith("_test.go") for y in a) else "") + " %d files" % sum(y.endswith(".go") for y in a)
        out.append((r, n, w.replace("github.com/crewlet/crewlet/", "")))
    return sorted(out, reverse=True)[:7]
while True:
    m = dict(l.split(":") for l in open("/proc/meminfo"))
    k = lambda n: int(m[n].split()[0]) // 1024
    used = k("MemTotal") - k("MemAvailable"); now = time.time() - t0
    if used > peak + 250 or now - last > 30:
        print(f"{now:5.0f}s used {used} of {k('MemTotal')} MB, swap {k('SwapTotal') - k('SwapFree')}", "; ".join(f"{r} {n} {w}" for r, n, w in who()), flush=True)
        last = now
    peak = max(peak, used)
    if os.path.exists("/tmp/vet.done"): print("peak", peak, "MB", flush=True); break
    time.sleep(1)
PY
nproc; free -m | head -3; date +%T; date +%T
python3 /tmp/watch.py & W=$!
/usr/bin/time -v  go list -export -test -deps -p 2 ./... 2> /tmp/vet.log > /dev/null; X=$?; touch /tmp/vet.done; wait $W
echo "vet exit $X $(date +%T)"; grep 'Elapsed\|User time' /tmp/vet.log; grep '\.go:[0-9]' /tmp/vet.log | head
exit $X
