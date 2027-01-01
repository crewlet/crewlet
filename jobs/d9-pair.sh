set -u
git checkout -q --force a4952abe811f5c12b06a7255f4fd55a4c0cbb255 && go test -race -c -o /tmp/old.test ./internal/e2e || exit 1
git checkout -q --force 44f5c4a82b2f7bd644f1e6ca199e08da41e60a0f && go test -race -c -o /tmp/new.test ./internal/e2e || exit 1
nproc; grep -m1 'model name' /proc/cpuinfo
cd internal/e2e
one() { /tmp/$1.test -test.run "^$2\$" -test.v -test.count=1 -test.timeout 5m > /tmp/one.log 2>&1 || grep -E -- '_test\.go:[0-9]+: |^panic|DATA RACE' /tmp/one.log | grep -v logsink | cut -c1-300 >> /tmp/bad.log
  grep -oE -- "--- (PASS|FAIL): $2 \([0-9.]*s\)" /tmp/one.log | sed 's/.*: [A-Za-z]* //; s/[()]//g'; }
turns() { for i in $(seq $2); do echo "$1 $3: old $(one old $3) new $(one new $3)"; done; }
turns alone 6 TestAStatelessNodesPartyRegistryReadsTheDirectory
turns alone 4 TestASeatOnAStatelessNodeWritesThroughADataNode
for i in 1 2 3 4 5 6; do (while :; do :; done) & done
turns loaded 6 TestAStatelessNodesPartyRegistryReadsTheDirectory
turns loaded 3 TestASeatOnAStatelessNodeWritesThroughADataNode
kill $(jobs -p)
echo "failures:"; cat /tmp/bad.log 2>/dev/null
exit 0
