set -uo pipefail
git apply ../rig/breaks/change.patch
npm install --no-audit --no-fund --prefix /tmp/q @qwen-code/qwen-code@0.32.0 2>&1 | tail -n 1
export PATH=/tmp/q/node_modules/.bin:$PATH
qwen --version
red=0
for i in 1 2 3 4; do
  CREWLET_CHECK_HARNESS=qwen-code go test -vet=off -count=1 -timeout 1500s -v \
    -run '^TestTheHarnessOnPathDoesWhatThisBuildReads$/^limit$' ./internal/harnesscheck > ../real.log 2>&1 || red=1
  grep -a "^ *--- \|^ok\|^FAIL\|ended as if" ../real.log | cut -c1-500
done
exit $red
