set -u
for i in 1 2 3 4 5 6 7 8; do (while :; do :; done) & done
go test -race -count=12 -timeout 38m -run '^TestANodeWhoseDatabaseWasReplacedGoesOn$' -v ./internal/engine > /tmp/m.log 2>&1; X=$?
echo "many: exit $X, passed $(grep -c -- '--- PASS: TestANodeWhoseDatabaseWasReplacedGoesOn/' /tmp/m.log), failed $(grep -c -- '--- FAIL: TestANodeWhoseDatabaseWasReplacedGoesOn/' /tmp/m.log)"; grep -E -- '_test\.go:[0-9]+: |^panic|DATA RACE|\.go:[0-9]+:[0-9]+: |--- FAIL' /tmp/m.log | fold -w 600 | head -120
kill $(jobs -p)
exit 0
