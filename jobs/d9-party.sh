set -u
go test -race -c -o /tmp/e2e.test ./internal/e2e || exit 1
cd internal/e2e
run() { /tmp/e2e.test -test.run '^TestAStatelessNodesPartyRegistryReadsTheDirectory$' -test.v -test.count=$2 -test.timeout 18m > /tmp/m.log 2>&1; X=$?
  echo "$1: exit $X, passed $(grep -c -- '--- PASS: TestAStateless' /tmp/m.log), failed $(grep -c -- '--- FAIL: TestAStateless' /tmp/m.log)"; grep -oE -- '--- (PASS|FAIL): TestAStateless[A-Za-z]* \([0-9.]*s\)' /tmp/m.log
  grep -E -- '_test\.go:[0-9]+: |^panic|DATA RACE|\.go:[0-9]+:[0-9]+: ' /tmp/m.log | grep -v logsink | cut -c1-500 | head -30; }
run "by itself" 4
for i in 1 2 3 4 5 6; do (while :; do :; done) & done
run "beside six busy loops" 8
kill $(jobs -p)
exit 0
