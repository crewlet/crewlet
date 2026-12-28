#!/usr/bin/env bash
# One job of a try: named cases, a package's suite, or seeds of the fleet model.
set -uo pipefail; export CREWLET_GO=$(command -v go)
kind=$1; shift
# A TREE THAT DOESN'T BUILD SAYS SO FIRST, with the compiler's own words, and runs nothing.
case $kind in dash | vets | on) ;; *) go build ./... > /tmp/build.log 2>&1 || { echo "@@ THE TREE DOES NOT BUILD, nothing ran:"; grep -v '^go: ' /tmp/build.log | cut -c1-400 | head -40; exit 3; } ;; esac
model() { go test -c -vet=off -o /tmp/ch.test ./internal/chatlet || exit 4; }
run() { (cd internal/chatlet && /tmp/ch.test -test.count=1 -test.v -test.timeout "${2:-5m}" -test.run "$1") > /tmp/m.log 2>&1; local rc=$?; died; return $rc; }
# Every job says it where the binary ended itself: it names no failed case then, and its counts are cut short.
died() { grep -aqE '^(panic: |fatal error: |SIG|unexpected fault)|test timed out' /tmp/m.log && echo "@@ THE BINARY DIED: $(grep -aE -m1 '^(panic: |fatal error: |SIG|unexpected fault)' /tmp/m.log | cut -c1-200)"; true; }
# tails is the last lines of each failed case's history, without the engine's own log beside it.
tails() { grep -aE '^    ( {4})?[a-z_]+_test\.go:[0-9]+:|^      |^ *=== NAME' "$1" | awk '/_test\.go:[0-9]+:/{f();n=0;h=$0;next} /=== NAME/{next} {a[n++]=$0} function f(){if(h=="")return;print "@@ " h;for(i=(n>11?n-11:0);i<n;i++)print substr(a[i],1,700)} END{f()}' | head -"${2:-150}"; }
clean() { grep -vE '^20|^=== |^--- |^\s+--- |^(PASS|FAIL|ok)' /tmp/m.log | sed 's/^ *//; s/CREWLET_CHAT_LOG@\?//g; s/afterReanchor=false//' | cut -c1-420; }
case $kind in
asay) # A-B...: the history of each such seed whose nodes ask, its repeats and long texts cut, and whether it is red muted too
	model
	for s in "$@"; do CREWLET_FLEET_MUTE=1 CREWLET_FLEET_SEEDS=$s run '^TestAFleetAsksWhatItHadRead/seeds$' 5m
		echo "@@@ $s MUTED: $(grep -oE '(!!|##) [A-Z]+.*' /tmp/m.log | cut -c1-120 | sort -u | head -2 | tr '\n' ' ')"
		CREWLET_FLEET_SEEDS=$s run '^TestAFleetAsksWhatItHadRead/seeds$' 5m
		clean | sed -E 's/created 2026[^ ]*//; s/2026-01-01T//g' | cut -c1-190 | uniq -c | sed 's/^ *1 /  /' | tail -n 60; done ;;
aseeds) # A-B...: seeds whose nodes ask; each red one again as it is without the question
	model; bad=0
	for s in "$@"; do
		CREWLET_FLEET_SEEDS=$s run '^TestAFleetAsksWhatItHadRead$' 60m
		echo "== $s passed $(grep -c '^        --- PASS' /tmp/m.log)"; grep -o '[0-9]* seeds: nodes asked.*' /tmp/m.log
		cp /tmp/m.log /tmp/a.log; R=$(grep -oE '^        --- FAIL: [^ ]*' /tmp/a.log | sed 's#.*/##')
		grep -oE '(!!|##) [A-Z]+.*' /tmp/a.log | sed 's/[0-9:]\{3,\}/N/g' | cut -c1-200 | sort | uniq -c | sort -rn | head -12
		for f in $R; do bad=1; CREWLET_FLEET_MUTE=1 CREWLET_FLEET_SEEDS=$f-$((f + 1)) run '^TestAFleetAsksWhatItHadRead/seeds$' 5m; w=$?
			CREWLET_FLEET_SEEDS=$f-$((f + 1)) run '^TestAFleetAsksWhatItHadRead/seeds$' 5m
			echo "SEED $f with the question muted rc $w; with it: $(grep -oE '(!!|##) [A-Z]+.*' /tmp/m.log | cut -c1-260 | sort -u | head -2 | tr '\n' ' ')"; done
	done
	exit $bad ;;
grp) # NAME...: the unbroken tree first, then each break
	RIG=$PWD/../rig exec bash "$PWD/../rig/run.sh" "$@" ;;
gates) # make test-gates, as CI's build + vet runs it
	sudo sysctl -q -w kernel.apparmor_restrict_unprivileged_userns=0
	make test-gates > /tmp/m.log 2>&1; rc=$?
	echo "== GATES rc $rc"; [ $rc = 0 ] && tail -n 6 /tmp/m.log | cut -c1-300 || { grep -E -- '--- FAIL|_test\.go:[0-9]+:|^FAIL|Error' /tmp/m.log | cut -c1-600 | head -60; tail -n 15 /tmp/m.log | cut -c1-400; }; exit $rc ;;
digest) # FILE NAME...: the operator's fingerprints of declarations
	(cd "$PWD/../rig/digest" && go build -o /tmp/digest .) && /tmp/digest "$@" ;;
pins) # BREAK|-...: the seeds that every run lives, under each break
	for n in "$@"; do
		git checkout -q -- .; [ "$n" = - ] || python3 "$PWD/../rig/brk.py" "$PWD/../rig" "$n" || exit 4
		model; run '^(TestCopiesPutBackKeepTheRules|TestAFleetAgreesWhoIsEvicted)$' 15m
		echo "== PINS $n: $(grep -c '^    --- PASS' /tmp/m.log) pass, red: $(grep -oE '^    --- FAIL: [^ ]*' /tmp/m.log | sed 's#.*FAIL: ##' | tr '\n' ' ')"
	done ;;
brk39) python3 "$PWD/../rig/brk3899.py" "$@" ;;
flaky) bash "$PWD/../rig/flaky3861.sh" "$1" ;;
stress) # REGEX COUNT TOGETHER [no: main's test] [how long an eviction waits]: the engine's test on one processor's time
	[ "${4:-}" = main ] && { git fetch -q --depth 1 origin main && git show FETCH_HEAD:internal/engine/rebuiltpeerlost_internal_test.go > internal/engine/rebuiltpeerlost_internal_test.go || exit 4; }
	[ -n "${5:-}" ] && sed -i "s/^const DefaultResolveBudget = 5 \* time.Second/const DefaultResolveBudget = $5 * time.Millisecond/" internal/statelog/publish.go
	go test -vet=off -c -o /tmp/e.test ./internal/engine || exit 4; git diff --stat | cat
	(cd internal/engine && GOMAXPROCS=1 /tmp/e.test -test.count="$2" -test.parallel "$3" -test.timeout 20m -test.run "$1") > /tmp/m.log 2>&1; rc=$?
	echo "== STRESS rc $rc pass $(grep -c '^--- PASS\|^PASS' /tmp/m.log)"; grep -oE '^--- FAIL.*|[A-Z_]+@[0-9]+:[0-9]+ on the log and this node has not applied it within [0-9]+s|^panic.*' /tmp/m.log | sort | uniq -c | head -20; grep -E '_test\.go:[0-9]+:' /tmp/m.log | cut -c1-400 | head -20; exit 0 ;;
brkset)
	bad=0
	for n in "$@"; do
		git checkout -q -- . && python3 "$PWD/../rig/brk.py" "$PWD/../rig" "$n" || { echo "BREAK $n DOES NOT APPLY"; bad=1; continue; }
		IFS='|' read -r pkgs re < <(python3 "$PWD/../rig/brkwhat.py" "$PWD/../rig" "$n" | sed 's/\t/|/')
		# shellcheck disable=SC2086 # packages are a list
		go test -vet=off -failfast -count=1 -timeout 10m -run "$re" $pkgs > /tmp/m.log 2>&1; rc=$?
		if grep -qE '^#|build failed' /tmp/m.log; then echo "BREAK $n DOES NOT BUILD"; { grep -E '\.go:|build failed|^#' /tmp/m.log; tail -n 5 /tmp/m.log; } | cut -c1-300 | head -9; bad=1
		elif [ $rc = 0 ] && ! grep -E '^ok' /tmp/m.log | grep -qv 'no tests to run'; then echo "BREAK $n RAN NO TEST"; bad=1
		elif [ $rc = 0 ]; then echo "BREAK $n UNNOTICED"; bad=1
		elif grep -qaE '^(panic|fatal error):|test timed out' /tmp/m.log; then echo "BREAK $n DIED: $(grep -aE -m1 '^(panic|fatal error):' /tmp/m.log | cut -c1-160) $(grep -oE '^--- FAIL: [^ ]*' /tmp/m.log | awk '{print $3}' | head -4 | tr '\n' ' ')"
		elif ! grep -qE '^--- FAIL: ' /tmp/m.log; then echo "BREAK $n RAN NO CASE (rc $rc): $(tail -n 2 /tmp/m.log | tr '\n' ' ' | cut -c1-200)"; bad=1
		else echo "BREAK $n red: $(grep -oE '^--- FAIL: [^ ]*' /tmp/m.log | awk '{print $3}' | head -4 | tr '\n' ' ')"; fi
	done
	exit $bad ;;
on) # REF KIND ARGS...: the same of another branch
	git fetch -q --depth 1 origin "$1" && git checkout -q FETCH_HEAD || exit 4
	shift; exec bash "$PWD/../rig/try.sh" "$@" ;;
brksay) # NAME...: what the cases of a break say
	for n in "$@"; do
		git checkout -q -- . && python3 "$PWD/../rig/brk.py" "$PWD/../rig" "$n" || exit 4
		IFS='|' read -r pkgs re < <(python3 "$PWD/../rig/brkwhat.py" "$PWD/../rig" "$n" | sed 's/\t/|/')
		go test -vet=off -count=1 -timeout 10m -run "$re" $pkgs > /tmp/m.log 2>&1; rc=$?
		echo "== SAY $n rc $rc"; grep -E '^(ok|FAIL|#)|^ *--- FAIL|_test\.go:[0-9]+:' /tmp/m.log | cut -c1-900 | head -24
	done ;;
mainpkg)
	R=$PWD/../rig; git fetch -q --depth 1 origin "$1" && mkdir /tmp/main && git archive FETCH_HEAD | tar x -C /tmp/main || exit 4
	{ cp "$2" "/tmp/main/$2" 2>/dev/null || cp "$R/$2" "/tmp/main/$2"; } && cd /tmp/main || exit 4
	echo "== MAIN $1"; go test -vet=off -count=1 -timeout 10m -run "$4" "$3" > /tmp/m.log 2>&1; rc=$?
	grep -E '^(ok|FAIL|#)|^\s*--- FAIL|\.go:[0-9]+:' /tmp/m.log | cut -c1-700 | head -20; exit $rc ;;
onmain | onpr)
	R=$PWD/../rig; git fetch -q --depth 1 origin "$1" && mkdir /tmp/main && git archive FETCH_HEAD | tar x -C /tmp/main && cd /tmp/main || exit 4
	rm -f internal/chatlet/fleet*_test.go; cp "$R/${kind}_world_test.go.txt" internal/chatlet/fleetworld_test.go; cp "$R/onmain_zz_test.go.txt" internal/chatlet/zz_test.go
	go test -vet=off -count=1 -v -run '^TestZZ$' ./internal/chatlet > /tmp/m.log 2>&1
	grep -v 'store_opened' /tmp/m.log | grep -E 'ZZ|^#|_test.go:|FAIL' | sed 's/^ *zz_test.go:[0-9]*: ZZ//' | cut -c1-330 | head -120 ;;
cases)
	model
	CREWLET_FLEET_SEEDS=0-1 run '^Test' 10m; rc=$?
	echo "rc $rc PASS $(grep -c '^--- PASS' /tmp/m.log)"; grep -oE '^\s*--- FAIL: [^ ]*' /tmp/m.log | awk '{print $3}' > /tmp/fails; cat /tmp/fails; tail -n 1 /tmp/m.log | cut -c1-200
	awk '{a[NR]=$0} END{for(i=1;i<=NR;i++){k=1;for(j=1;j<=NR;j++)if(index(a[j],a[i]"/")==1)k=0;if(k)print a[i]}}' /tmp/fails | head -20 | while read -r t; do
		CREWLET_FLEET_SEEDS=0-1 run "^$(echo "$t" | sed 's#/#$/^#g')\$" 1m; echo "=== $t"; clean | tail -n 11; done
	# A BINARY THAT DIED names no failed case, so its status decides.
	[ $rc = 0 ] && [ ! -s /tmp/fails ] && exit 0
	CREWLET_FLEET_SEEDS=0-1 run '^Test' 10m; grep -aE -m1 -A45 '^(panic|fatal error|SIG|unexpected fault)|test timed out' /tmp/m.log | cut -c1-260
	echo "== running then"; grep -aE '^=== (RUN|CONT)|^--- ' /tmp/m.log | tail -n 12; exit 1 ;;
reach)
	model
	for s in "$@"; do
		if [ "$s" = cases ]; then CREWLET_FLEET_SEEDS=0-1 run '^Test' 15m; else CREWLET_FLEET_SEEDS=$s run '^TestAFleetAgreesWhoIsEvicted$' 40m; fi
		echo "== REACH $s fails $(grep -c '^ *--- FAIL' /tmp/m.log)"
		grep -o 'ZZHIT.*' /tmp/m.log | awk '$3=="WORLD"{w[$2]=$4; next} {t=$3; for(i=4;i<=NF;i++) t=t" "$i; k=t"|"w[$2]; if(!(k in s)){s[k]=1; n[t]++; if(n[t]<=14) l[t]=l[t]" "w[$2]}} END{for(t in n) print "HIT", t, n[t], l[t]}' | sed 's/TestAFleetAgreesWhoIsEvicted.//g'
	done ;;
histc) # SEED...: as hist, each verb with its plan, refusals cut
	model
	for s in "$@"; do CREWLET_FLEET_SEEDS=$s-$((s + 1)) run '^TestAFleetAgreesWhoIsEvicted$' 5m; echo "== HIST $s"; grep -vE '^20|^=== |^(PASS|FAIL|ok)' /tmp/m.log | sed 's/^ *//; s/CREWLET_CHAT_LOG@\?//g' | awk '/re-anchors: refused/{print substr($0,1,230);next}{print substr($0,1,900)}' | awk '/!!/{print; if(n++>=2) exit; next}{print}'; done; true ;;
histp) # SEED...: as hist, each verb with its plan, whole
	model
	for s in "$@"; do CREWLET_FLEET_SEEDS=$s-$((s + 1)) run '^TestAFleetAgreesWhoIsEvicted$' 5m; echo "== HIST $s"; grep -vE '^20|^=== |^(PASS|FAIL|ok)' /tmp/m.log | sed 's/^ *//; s/CREWLET_CHAT_LOG@\?//g' | awk '/re-anchors: refused/{print substr($0,1,1000);next}{print substr($0,1,900)}' | awk '/!!/{print; if(n++>=1) exit; next}{print}'; done; true ;;
hist)
	model
	for s in "$@"; do CREWLET_FLEET_SEEDS=$s-$((s + 1)) run '^TestAFleetAgreesWhoIsEvicted$' 5m; echo "== HIST $s"; clean | awk '/!!|##/ || !/^[0-9]+$|READS level|heartbeat stays|broker did not answer/' | sed -E 's/ rows evict / ev /g; s/ up map.*//' | awk '{k=$0} /^log /{if(k==p)next; p=k} {print}' | awk '{a[NR]=$0} END{for(i=1;i<=NR;i++) print substr(a[i],1,i>NR-6?1100:200)}' | tail -n 60; done ;;
brk)
	python3 "$PWD/../rig/brk.py" "$PWD/../rig" "$1" || exit 4
	name=$1; shift; model; echo "BREAK $name"
	for s in "$@"; do
		a=${s%-*} b=${s#*-}; [ "$a" = "$b" ] && b=$((a + 1))
		CREWLET_FLEET_SEEDS=$a-$b run '^TestAFleetAgreesWhoIsEvicted$' 40m
		echo "reached $(grep -c REACHED /tmp/m.log)"
		echo "== $a-$b red: $(grep -oE '^    --- FAIL: [^ ]*' /tmp/m.log | sed 's#.*/##' | head -20 | tr '\n' ' ')"
		grep -oE '(!!|##) (LOST|READS|BOTH|DEAD|[A-Z]+).*' /tmp/m.log | cut -c1-200 | sort -u | head -3
	done ;;
brkone)
	python3 "$PWD/../rig/brk.py" "$PWD/../rig" "$1" || exit 4
	model; echo "BREAK $1"; CREWLET_FLEET_SEEDS=0-1 run "$2" 10m; grep -c REACHED /tmp/m.log
	grep -oE '^\s*--- FAIL: [^ ]*' /tmp/m.log; clean | grep -v REACHED | tail -n 50 ;;
brkpkg)
	python3 "$PWD/../rig/brk.py" "$PWD/../rig" "$1" || exit 4
	echo "BREAK $1"; go test -vet=off -count=1 -timeout 10m -run "$3" "$2" > /tmp/m.log 2>&1; died; grep -E "^\s*--- FAIL|^(ok|FAIL)|\.go:[0-9]+:" /tmp/m.log | cut -c1-300 | head -20 ;;
hang)
	go test -vet=off -count=1 -v -timeout "$3" -run "$2" "$1" > /tmp/m.log 2>&1
	grep -E '^\s+[a-z_]+\.go:[0-9]+:.*(RESULT|INPUTS)' /tmp/m.log | cut -c1-3000 | head -60
	python3 - <<'PY'
import re
s=open('/tmp/m.log',errors='replace').read(); i=s.find('panic: test timed out')
print('timed out' if i>=0 else 'ended by itself'); n=0
for g in s[max(i,0):].split('\n\n'):
    if g.startswith('goroutine') and 'crewlet/' in g:
        n+=1
        if n<9: print('\n'.join(l[:200] for l in g.split('\n')[:44])); print()
PY
	;;
race) # PKG REGEX COUNT: vet, then the rounds under the race detector
	go vet "$1" || exit 3; echo "vet ok"
	go test -race -vet=off -count="$3" -v -timeout 25m -run "$2" "$1" > /tmp/m.log 2>&1; rc=$?
	echo "rc $rc pass $(grep -cE "^--- PASS" /tmp/m.log) fail $(grep -cE "^--- FAIL" /tmp/m.log) races $(grep -c 'DATA RACE' /tmp/m.log)"; exit $rc ;;
say)
	go test -vet=off -count="$3" -v -timeout 15m -run "$2" "$1" > /tmp/m.log 2>&1; rc=$?
	died; echo "pass $(grep -cE "^--- PASS" /tmp/m.log) fail $(grep -cE "^--- FAIL" /tmp/m.log)"; grep -E "^\s*--- FAIL|^\s+[a-z_]+\.go:[0-9]+:|^(ok|FAIL|#)" /tmp/m.log | grep -v "a forced reanchor while" | cut -c1-7000 | head -40; [ $rc = 0 ] || tails /tmp/m.log; exit $rc ;;
part) # PKG I N: the Ith of N parts of a package's tests, under race, with the git the suite pins
	{ sudo apt-get update && sudo apt-get install -y --no-install-recommends libcurl4-openssl-dev zlib1g-dev; } > /tmp/apt.log 2>&1 || { tail -5 /tmp/apt.log; exit 4; }
	bin=$(scripts/git.sh node) || exit 4; export PATH="$bin:$PATH"
	go test -race -vet=off -c -o /tmp/part.test "$1" || exit 3
	cd "$1" || exit 4
	R=$(/tmp/part.test -test.list '^Test' | grep '^Test' | awk -v i="$2" -v n="$3" 'NR%n==i' | paste -sd'|'); echo "tests here: $(echo "$R" | tr '|' '\n' | wc -l)"
	/tmp/part.test -test.count=1 -test.timeout 65m -test.v -test.run "^($R)\$" > /tmp/m.log 2>&1; rc=$?
	echo "rc $rc pass $(grep -acE '^--- PASS' /tmp/m.log) fail $(grep -acE '^--- FAIL' /tmp/m.log) skip $(grep -acE '^--- SKIP' /tmp/m.log) races $(grep -ac 'DATA RACE' /tmp/m.log)"
	grep -aE '^ *--- (FAIL|SKIP)|^(FAIL|panic)' /tmp/m.log | cut -c1-300 | head -40
	[ $rc = 0 ] || grep -aE '^ +[a-z0-9_]+_test.go:[0-9]+:' /tmp/m.log | cut -c1-900 | head -60
	exit $rc ;;
dash) # the dashboard's formatting, types and unit suite, whole
	v=$(grep -m1 -oE 'node-version: *[^ ]+' .github/workflows/ci.yml | sed 's/.*: *//' | tr -d "'\""); sudo n "$v" > /tmp/n.log 2>&1 || { tail -5 /tmp/n.log; exit 4; }; hash -r; node --version
	cd dashboard && npm ci > /tmp/n.log 2>&1 || { tail -20 /tmp/n.log; exit 4; }
	npm run format:check > /tmp/f.log 2>&1; a=$?; tail -n 8 /tmp/f.log
	npm run build > /tmp/b.log 2>&1; b=$?; [ $b = 0 ] || tail -n 30 /tmp/b.log
	npm run typecheck > /tmp/c.log 2>&1; c=$?; tail -n 12 /tmp/c.log
	npm test > /tmp/m.log 2>&1; d=$?; tail -n 40 /tmp/m.log | cut -c1-300
	echo "== DASH format $a build $b types $c tests $d"; exit $((a|b|c|d)) ;;
lint) # PKGS…: the linter of the newest release, as ci.yml runs it
	GOBIN=/tmp/lintbin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest > /tmp/m.log 2>&1 || { tail -5 /tmp/m.log; exit 4; }
	/tmp/lintbin/golangci-lint run --timeout 20m "$@" > /tmp/m.log 2>&1; rc=$?
	echo "== LINT rc $rc"; tail -n 60 /tmp/m.log | cut -c1-300; exit $rc ;;
logs) # PKG REGEX PATTERN: the engine's own log lines whose event matches, the first and last two of each event, node and domain
	go test -vet=off -count=1 -v -timeout 15m -run "$2" "$1" > /tmp/m.log 2>&1; died
	python3 - "$3" <<'PY'
import re,sys
pat=re.compile(sys.argv[1]); seen={}; keep=[]
for i,l in enumerate(open('/tmp/m.log',errors='replace')):
    l=l.rstrip('\n')
    if re.match(r'--- |\s+\S+_test\.go:\d+:',l): keep.append((i,l[:1500])); continue
    w=l.split()
    if len(w)<5 or not l.startswith('20') or not pat.search(w[4]): continue
    at=lambda k:(re.search(r'\b'+k+r'=(\S+)',l) or [0,''])[1]
    seen.setdefault((w[4],at('node'),at('domain')),[]).append((i,re.sub(r'detail=".*?"( |$)','',l)[:700]))
for k,v in seen.items(): keep+=[(i,l+(f'  [x{len(v)}]' if len(v)>1 else '')) for i,l in (v if len(v)<4 else v[:2]+v[-1:])]
print('\n'.join(l for _,l in sorted(keep)[:60]))
PY
	;;
look)
	go test -vet=off -count=1 -v -timeout 15m -run "$2" "$1" > /tmp/m.log 2>&1; died; grep -aE "^(LOOK|HIST|ok|FAIL|panic|#)|\.go:[0-9]+:" /tmp/m.log | cut -c1-2400 | head -${3:-70} ;;
one)
	model
	for t in "$@"; do CREWLET_FLEET_SEEDS=0-1 run "^$t\$" 5m; echo "== ONE $t $(grep -c '^--- PASS' /tmp/m.log)"; clean | tail -n 60; done ;;
vets)
	bad=0
	for c in "$@"; do
		rm -rf /tmp/step; mkdir /tmp/step; git fetch -q --depth 1 origin "$c" && git archive FETCH_HEAD | tar x -C /tmp/step || exit 4
		(cd /tmp/step && go build ./... && go vet ./internal/chatlet ./internal/statelog/... ./internal/engine ./internal/coord/... ./cmd/crewlet) > /tmp/m.log 2>&1; rc=$?
		echo "== VETS $c rc $rc"; [ $rc = 0 ] || bad=1; grep -E '^#|\.go:[0-9]+:' /tmp/m.log | cut -c1-260 | head -20
	done
	exit $bad ;;
step)
	bad=0
	for c in "$@"; do
		rm -rf /tmp/step; mkdir /tmp/step; git fetch -q --depth 1 origin "$c" && git archive FETCH_HEAD | tar x -C /tmp/step || exit 4
		echo "== STEP $c"
		(cd /tmp/step && go build ./... && go vet ./internal/chatlet ./internal/statelog/... ./internal/engine ./internal/coord/... ./internal/gitlet/... ./internal/worklet ./internal/doclet ./internal/*domain ./internal/artifact* ./cmd/crewlet &&
			go test -vet=off -count=1 -timeout 25m ./internal/statelog ./internal/statelog/statelogtest &&
			go test -vet=off -count=1 -timeout 25m -run 'Fleet|Evict|Reanchor|Restore|Trim|Peer|Node|Log' ./internal/chatlet) > /tmp/m.log 2>&1 || bad=1
		grep -E '^(ok|FAIL|#)|--- FAIL|\.go:[0-9]+:' /tmp/m.log | cut -c1-260 | head -30
	done
	exit $bad ;;
fp)
	RIG=$PWD/../rig; mkdir /tmp/fp; cp "$RIG/fingerprint.go.txt" /tmp/fp/fingerprint.go; cp "$RIG/fpmain.go.txt" /tmp/fp/main.go; (cd /tmp/fp && printf 'module fp\ngo 1.27\n' > go.mod && go build -o /tmp/fpbin .) || exit 4
	for c in "$@"; do rm -rf /tmp/of; mkdir /tmp/of; git fetch -q --depth 1 origin "$c" && git archive FETCH_HEAD internal/engine | tar x -C /tmp/of || exit 4
		echo "== FP $c"; (cd /tmp/of && /tmp/fpbin internal/engine/evicted.go '(*stateLog).fleetGenerations' internal/engine/statelog.go '(*stateLog).start'); done ;;
suiteof)
	c=$1; shift; mkdir /tmp/of; git fetch -q --depth 1 origin "$c" && git archive FETCH_HEAD | tar x -C /tmp/of && cd /tmp/of || exit 4
	echo "== OF $c"; go test -vet=off -count=1 -timeout 25m -v "$@" > /tmp/m.log 2>&1; rc=$?
	echo "pass $(grep -c '^--- PASS' /tmp/m.log) fail $(grep -c '^--- FAIL' /tmp/m.log)"; grep '^--- FAIL' /tmp/m.log | sort | uniq -c | head -20
	grep -E '^\s+[a-z_]+\.go:[0-9]+:' /tmp/m.log | cut -c1-6000 | sort | uniq -c | head -20; exit $rc ;;
suite)
	go vet "$@" 2>&1 | head -40
	go test -vet=off -count=1 -timeout 25m "$@" > /tmp/m.log 2>&1; rc=$?
	grep -E '^(ok|FAIL|---)|^\s+--- FAIL|panic:' /tmp/m.log | cut -c1-200 | head -60
	grep -E '^\s+[a-z_]+\.go:[0-9]+:' /tmp/m.log | cut -c1-6000 | head -40
	exit $rc ;;
seeds)
	model; bad=0
	for s in "$@"; do
		a=${s%-*} b=${s#*-}; [ "$a" = "$b" ] && b=$((a + 1))
		CREWLET_FLEET_SEEDS=$a-$b run '^TestAFleetAgreesWhoIsEvicted$' 40m
		echo "== $a-$b passed $(grep -c '^    --- PASS' /tmp/m.log) of $((b - a))"
		[ "$(grep -c '^    --- PASS' /tmp/m.log)" = $((b - a)) ] || bad=1 # a binary that died names no seed
		for f in $(grep -oE '^    --- FAIL: [^ ]*' /tmp/m.log | sed 's#.*/##'); do bad=1; echo "SEED $f"; done
		if [ $((b - a)) = 1 ]; then grep -oE '(!!|##) (LOST|READS|BOTH|DEAD|[A-Z]+).*' /tmp/m.log | cut -c1-330 | sort -u | head -4
		else grep -oE '(!!|##) (LOST|READS|BOTH|DEAD|[A-Z]+).*' /tmp/m.log | sed 's/[0-9:]\{3,\}/N/g' | cut -c1-200 | sort | uniq -c | sort -rn | head -12; fi
	done
	exit $bad ;;
esac
