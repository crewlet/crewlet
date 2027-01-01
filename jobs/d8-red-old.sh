set -u
for i in 1 2 3 4 5 6 7 8; do (while :; do :; done) & done
go test -race -count=30 -timeout 30m -run '^TestADamagedCopyIsRepairedAtOneAskingOfTheEngine$' -v ./internal/engine > /tmp/m.log 2>&1; X=$?
echo "many: exit $X, passed $(grep -c -- '--- PASS: TestADamaged' /tmp/m.log), failed $(grep -c -- '--- FAIL: TestADamaged' /tmp/m.log)"; grep -E '_test\.go:[0-9]+: |^panic|DATA RACE|\.go:[0-9]+:[0-9]+: ' /tmp/m.log | cut -c1-400 | head -40
kill $(jobs -p)
exit 0
