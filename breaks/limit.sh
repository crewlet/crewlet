set -uo pipefail
[ "$1" = with ] && git apply ../rig/breaks/change.patch
python3 ../rig/breaks/say.py
npm install --no-audit --no-fund --prefix /tmp/q @qwen-code/qwen-code@0.28.4 2>&1 | tail -n 1
export PATH=/tmp/q/node_modules/.bin:$PATH
CREWLET_CHECK_HARNESS=qwen-code go test -vet=off -count=1 -timeout 1500s -v \
  -run '^TestTheHarnessOnPathDoesWhatThisBuildReads$/^limit$' ./internal/harnesscheck > ../real.log 2>&1
S=$?
grep -a "^ *--- \|^ok\|^FAIL\|SEEN\|request [0-9]* over\|broke\|ended as if" ../real.log | cut -c1-900
exit $S
