set -u
go test -race -count=1 -timeout 20m -run '^TestANodeWhoseDatabaseWasReplacedGoesOn$' -v ./internal/engine > /tmp/m.log 2>&1; X=$?
echo "as it is: exit $X"; grep -E -- '^ *--- [A-Z]+: |_test\.go:[0-9]+: |^panic|DATA RACE|\.go:[0-9]+:[0-9]+: ' /tmp/m.log | cut -c1-300 | head -30
sed -i 's/^\t\tstandInsLeave(t, back.Coord)$/\t\t_ = back.Coord/' internal/engine/reanchor_internal_test.go; git diff --stat | cat
go test -race -count=1 -timeout 20m -run '^TestANodeWhoseDatabaseWasReplacedGoesOn$' -v ./internal/engine > /tmp/n.log 2>&1; Y=$?
echo "taken out: exit $Y"; grep -E -- '^ *--- [A-Z]+: |_test\.go:[0-9]+: |^panic|DATA RACE|\.go:[0-9]+:[0-9]+: ' /tmp/n.log | cut -c1-300 | head -30
[ $X = 0 ] && [ $Y != 0 ]
