#!/bin/bash
# the unbroken tree first, then each break, by its named test alone
R=${RIG:-$PWD/zzrig}; declare -A seen
for n in "$@"; do
	IFS='|' read -r pkgs re < <(python3 $R/brkwhat.py $R "$n" | sed 's/\t/|/')
	k="$pkgs|$re"; [ -n "${seen[$k]}" ] && continue; seen[$k]=1
	go test -vet=off -count=1 -timeout 15m -run "$re" $pkgs > /tmp/m.log 2>&1 || echo "UNBROKEN RED $k: $(grep -aE '^#|--- FAIL|_test.go:[0-9]+:' /tmp/m.log | head -4 | cut -c1-300)"
	grep -aqE '^ok' /tmp/m.log && ! grep -aE '^ok' /tmp/m.log | grep -qv 'no tests to run' && echo "UNBROKEN RAN NOTHING $k"
done
echo "UNBROKEN done ${#seen[@]}"
for n in "$@"; do
	f=$(python3 - "$R" "$n" <<'P'
import sys,runpy
r,n=sys.argv[1:3]; sys.argv=['x','--none']
src=open(r+'/runrb.py').read(); ns={}; exec(src[:src.rindex('\n]')+2],ns)
print([b for b in ns['BREAKS'] if b[0]==n][0][1])
P
)
	cp "$f" /tmp/keep; python3 $R/brk.py $R "$n" 2>/tmp/e || { echo "BREAK $n DOES NOT APPLY: $(tail -n1 /tmp/e | cut -c1-200)"; continue; }
	IFS='|' read -r pkgs re < <(python3 $R/brkwhat.py $R "$n" | sed 's/\t/|/')
	go test -vet=off -failfast -count=1 -timeout 10m -run "$re" $pkgs > /tmp/m.log 2>&1; rc=$?
	if grep -aqE '^#|build failed' /tmp/m.log; then echo "BREAK $n DOES NOT BUILD: $(grep -aE '\.go:' /tmp/m.log | head -2 | cut -c1-200)"
	elif [ $rc = 0 ]; then echo "BREAK $n UNNOTICED"
	elif ! grep -aqE '^--- FAIL: ' /tmp/m.log; then echo "BREAK $n DIED OR RAN NO CASE rc $rc: $(grep -aE -m1 '^(panic|fatal error)' /tmp/m.log | cut -c1-200)"
	else echo "BREAK $n red: $(grep -aoE '^--- FAIL: [^ ]*' /tmp/m.log | awk '{print $3}' | tr '\n' ' ')"; fi
	cp /tmp/keep "$f"
done
