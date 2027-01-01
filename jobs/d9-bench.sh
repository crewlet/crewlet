set -u
cp rig/breaks/linkbench_test.go.txt internal/queue/jetstream/linkbench_internal_test.go
go test -count=1 -timeout 20m -run '^TestMeasureTheLinkOverTheAPI$' -v ./internal/queue/jetstream > /tmp/b.log 2>&1; X=$?
echo "exit $X"; grep -E 'MEASURED|_test\.go:[0-9]+:|^panic|^FAIL|^ok|\.go:[0-9]+:[0-9]+: ' /tmp/b.log | cut -c1-300 | head -60; nproc
exit $X
