set -uo pipefail
mkdir -p /tmp/q; npm install --no-audit --no-fund --prefix /tmp/q "@qwen-code/qwen-code@$1" 2>&1 | tail -n 1
export PATH=/tmp/q/node_modules/.bin:$PATH
CREWLET_CHECK_HARNESS=qwen-code CREWLET_CHECK_REPORT=/tmp/report.txt go test -vet=off -count=1 -timeout 1500s -v \
  -run '^TestTheHarnessOnPathDoesWhatThisBuildReads$' ./internal/harnesscheck > ../real.log 2>&1
S=$?
grep -a "^ *--- \|^ok\|^FAIL\|: err " ../real.log | cut -c1-400
echo REPORT; head -c 6000 /tmp/report.txt; echo LEARN
grep -a -A16 " learn: err" ../real.log | cut -c1-600
exit $S
