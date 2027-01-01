set -u
go test -race -count=1 -v -timeout 38m ./internal/queue/jetstream ./internal/queue/jetstream/linktest ./internal/sockcount ./internal/fleetlink ./internal/nodetls ./internal/unproven ./internal/httpx/... ./internal/objstore/s3obj ./internal/artifactrender/internal/cdp > /tmp/s.log 2>&1; X=$?
echo "exit $X"; grep -v 'logsink' /tmp/s.log | grep -E '^(ok|FAIL|--- FAIL)|^ +--- FAIL|_test\.go:[0-9]+: |DATA RACE|^panic|\.go:[0-9]+:[0-9]+: ' | cut -c1-700 | head -160
echo "passed $(grep -c -- '^--- PASS' /tmp/s.log)"; grep -oE -- '^--- PASS: (TestTheAPITakes|TestAnAPIWithout|TestAStartingNode|TestAMemberThatServes|TestTheWayIn|TestANodeThatKnows|TestALeaf|TestAList|TestTheListener|TestAMembersOwn|TestEveryNil|TestALink|TestANode)[A-Za-z0-9]*' /tmp/s.log | head -60
grep -A 60 'WARNING: DATA RACE' /tmp/s.log | cut -c1-220 | sed 's/^/race| /' | head -190
exit $X
