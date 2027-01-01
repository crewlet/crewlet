set -u
go test -race -count=1 -timeout 38m -run '^TestA[T-Z]|^TestA[a-z0-9_]|^Test[B-L]' ./internal/engine > /tmp/s.log 2>&1; X=$?
echo "exit $X"; grep -v 'logsink' /tmp/s.log | grep -E '^(ok|FAIL|---)|^ +--- |_test\.go:[0-9]+: |DATA RACE|^panic|\.go:[0-9]+:[0-9]+: ' | cut -c1-600 | head -160
grep -A 60 'WARNING: DATA RACE' /tmp/s.log | cut -c1-220 | sed 's/^/race| /' | head -190
exit $X
