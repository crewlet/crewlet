set -u
NAMES='^(TestADutyIsNotTakenBackAsTheNodeStops|TestADeclinedDutysLeaseIsGivenBack|TestARigAsksAgainWhatTheStoreCouldNotAnswer|TestOnlyAnUnavailableStoreIsAskedAgain)$'
go test -race -count=1 -timeout 9m -run "$NAMES" -v ./internal/engine > /tmp/m.log 2>&1; X=$?
echo "as it is: exit $X"; grep -E -- '^ *--- (PASS|FAIL)|_test\.go:[0-9]+: |^panic|DATA RACE|\.go:[0-9]+:[0-9]+: ' /tmp/m.log | grep -v logsink | cut -c1-400 | head -40
python3 - <<'PY'
p = "internal/engine/run.go"
t = open(p).read()
a, b = "\te.stopObjectCollector()\n", "\te.releaseDuties(ctx)\n"
assert t.count(a) == 1 and t.count(b) == 1
open(p, "w").write(t.replace(b, "").replace(a, b + a))
PY
go test -race -count=1 -timeout 9m -run '^TestADutyIsNotTakenBackAsTheNodeStops$' -v ./internal/engine > /tmp/n.log 2>&1; Y=$?
echo "given back first: exit $Y"; grep -E -- '^ *--- (PASS|FAIL)|_test\.go:[0-9]+: |^panic|DATA RACE|\.go:[0-9]+:[0-9]+: ' /tmp/n.log | grep -v logsink | cut -c1-400 | head -40
python3 - <<'PY'
p = "internal/engine/storeanswer_internal_test.go"
t = open(p).read()
a = " || errors.Is(err, queue.ErrNotLive) {"
assert t.count(a) == 1
open(p, "w").write(t.replace(a, " || err == queue.ErrNotLive {"))
PY
go test -race -count=1 -timeout 9m -run '^TestOnlyAnUnavailableStoreIsAskedAgain$' -v ./internal/engine > /tmp/o.log 2>&1; Z=$?
echo "a closed store asked again: exit $Z"; grep -E -- '^ *--- (PASS|FAIL)|_test\.go:[0-9]+: |^panic|DATA RACE|\.go:[0-9]+:[0-9]+: ' /tmp/o.log | grep -v logsink | cut -c1-400 | head
exit $X
