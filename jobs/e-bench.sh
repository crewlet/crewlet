set -u
cp $(find rig -name linkbench2.txt | head -1) internal/queue/jetstream/linkbench2_test.go; nproc; for i in 1 2 3; do go test -count=1 -timeout 12m -v -run TestMeasureTheLinkOverTheAPI ./internal/queue/jetstream 2>&1 | grep -E 'MEASURED|^ok|^FAIL|^--- FAIL'; done
