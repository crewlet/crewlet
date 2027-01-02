set -u
for p in busybox:busybox dash:dash bash:bash mksh:mksh; do command -v ${p##*:} > /dev/null || { sudo apt-get update -q > /dev/null 2>&1; sudo apt-get install -y --no-install-recommends ${p%%:*} > /dev/null 2>&1; }; done; dpkg -S $(command -v busybox); export CREWLET_REQUIRE_PREREQUISITES=1

go test -race -count=1 -v -timeout 20m ./internal/nodeprogram ./internal/nodebudget/nodeshape ./internal/docsgate ./internal/docslinks ./internal/wordsgate > /tmp/s.log 2>&1; X=$?
echo "exit $X"; grep -v 'logsink' /tmp/s.log | grep -E '^(ok|FAIL|--- FAIL)|^ +--- FAIL|[a-z_]+\.go:[0-9]+: |DATA RACE|^panic|\.go:[0-9]+:[0-9]+: ' | cut -c1-700 | head -260
P=$(grep -c -- '^--- PASS' /tmp/s.log); echo "passed $P"; [ $X = 0 ] || [ "$P" -gt 0 ] || grep -v 'logsink' /tmp/s.log | tail -n 40 | cut -c1-500
grep -A 60 'WARNING: DATA RACE' /tmp/s.log | cut -c1-220 | sed 's/^/race| /' | head -190
exit $X
