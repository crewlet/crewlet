set -u
export GOTOOLCHAIN=auto GOGC=60; date +%T
git clone -q --branch feat/node-managed-by https://github.com/crewlet/crewlet-operator /tmp/op && cd /tmp/op
git log --format=%h -1; [ "$(git rev-parse --short=8 HEAD)" = "44115c31" ] || echo "NOT THE COMMIT MEANT"
make crewlet CREWLET_VERSION=7de84ee73c8587b82d5e04c84a5af4ddeb99b09a > /tmp/crewlet.log 2>&1; echo "engine $? $(date +%T)"; tail -3 /tmp/crewlet.log
export CREWLET_BIN="$PWD/bin/crewlet"
gofmt -l internal test api cmd | head
go vet ./internal/render/ ./test/docs/ 2>&1 | tail -20; echo "vet done $(date +%T)"
go test -count=1 -timeout 30m ./internal/render/ -v > /tmp/render.log 2>&1; echo "render $?"
grep -E '^(--- FAIL|--- SKIP|FAIL|panic|ok)|\.go:[0-9]+:' /tmp/render.log | cut -c1-900 | head -80
echo "passed $(grep -c -- '^--- PASS' /tmp/render.log) failed $(grep -c -- '^--- FAIL' /tmp/render.log) skipped $(grep -c -- '^--- SKIP' /tmp/render.log)"
date +%T
