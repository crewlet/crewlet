set -u
go test -race -count=1 -v -timeout 35m -run '^(TestAnEvictedNode.*|TestANodeEvicted.*|TestAnEviction.*|TestASeatOwnsTheRunsAClockAheadNumberedOnceTheCounterIsLost|TestCodeHoldsReadsRowsAndEverySeatHolder|TestANodeWhoseDatabaseWasReplacedGoesOn|TestADamagedCopyIsRepairedAtOneAskingOfTheEngine)$' ./internal/engine > /tmp/s.log 2>&1; X=$?
echo "exit $X"; grep -v 'logsink' /tmp/s.log | grep -E '^(ok|FAIL|---)|^ +--- |_test\.go:[0-9]+: |DATA RACE|^panic|\.go:[0-9]+:[0-9]+: ' | cut -c1-600 | head -160
grep -A 60 'WARNING: DATA RACE' /tmp/s.log | cut -c1-220 | sed 's/^/race| /' | head -190
exit $X
