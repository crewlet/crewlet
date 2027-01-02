#!/bin/bash
# gc.sh engine|others: what some tests cost under other collector settings, on one machine
T=$RUNNER_TEMP/gc; mkdir -p "$T"; grep -m1 'model name' /proc/cpuinfo; free -g | sed -n 2p
pkgs=()
while IFS=$'\t' read -r p t; do n=${p//\//_}; pkgs+=("$n"); echo "$p" > "$T/$n.pkg"; printf '%s' "$t" > "$T/$n.tests"
  go test -race -vet=off -c -o "$T/$n.test" "./$p" || exit 1; done < "$RUNNER_TEMP/rig/$1.txt"
export CREWLET_REQUIRE_PREREQUISITES=0
for round in 1 2; do for v in "GOGC=100" "GOGC=200" "GOGC=400" "GOGC=800"; do for n in "${pkgs[@]}"; do
  ( cd "$(cat "$T/$n.pkg")" && env $v python3 - "$T/$n.test" "$T/$n.tests" "$v" "$n" <<'PY'
import resource,subprocess,sys,time
b,tests,v,n=sys.argv[1:]; s=time.time()
r=subprocess.run([b,'-test.count=1','-test.timeout','400s','-test.run',open(tests).read()],stdout=subprocess.PIPE,stderr=subprocess.STDOUT,errors='replace')
u=resource.getrusage(resource.RUSAGE_CHILDREN)
print('RUN %-16s %-10s user %6.1f sys %5.1f cpu %6.1f real %5.1f peak %5d MB  %s'%(n,v,u.ru_utime,u.ru_stime,u.ru_utime+u.ru_stime,time.time()-s,u.ru_maxrss//1024,r.stdout.strip().split('\n')[-1][:60]),flush=True)
PY
  ); done; done; done
