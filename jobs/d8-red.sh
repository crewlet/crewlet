set -u
go test -race -count=1 -v -timeout 20m -run '^(TestASeatOwnsTheRunsAClockAheadNumberedOnceTheCounterIsLost|TestAnAnswerToARunParkedBeforeAGracefulRestartIsRecordedAfterIt|TestAnUnreadableRunRecordStopsNeitherTheBootNorTheSeat|TestCodeHoldsReadsRowsAndEverySeatHolder|TestANodeThatStopsServesABoxUntilItsRunsResultIsKept|TestADamagedCopyIsRepairedAtOneAskingOfTheEngine)$' ./internal/engine > /tmp/s.log 2>&1; X=$?
echo "exit $X"; grep -v 'logsink' /tmp/s.log | grep -E '^(ok|FAIL|---)|^ +--- |_test\.go:[0-9]+: |DATA RACE|^panic|\.go:[0-9]+:[0-9]+: ' | cut -c1-600 | head -160
grep -A 60 'WARNING: DATA RACE' /tmp/s.log | cut -c1-220 | sed 's/^/race| /' | head -190
R=$X

for i in 1 2 3 4 5 6 7 8; do (while :; do :; done) & done
go test -race -count=30 -timeout 30m -run '^TestADamagedCopyIsRepairedAtOneAskingOfTheEngine$' -v ./internal/engine > /tmp/m.log 2>&1; X=$?
echo "many: exit $X, passed $(grep -c -- '--- PASS: TestADamaged' /tmp/m.log), failed $(grep -c -- '--- FAIL: TestADamaged' /tmp/m.log)"; grep -E '_test\.go:[0-9]+: |^panic|DATA RACE|\.go:[0-9]+:[0-9]+: ' /tmp/m.log | cut -c1-400 | head -40
kill $(jobs -p)
exit $((R + X))
