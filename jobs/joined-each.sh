set -u
show() { echo "$1: $2"; grep -A70 "WARNING: DATA RACE" /tmp/$1.log | cut -c1-240 | head -90; grep -E "^(ok|FAIL|---|panic)|_test.go:[0-9]+:|^# |: undefined|cannot use|not enough arguments|too many arguments|declared and not used|imported and not used|^\s+--- FAIL" /tmp/$1.log | grep -v "^--- PASS" | cut -c1-1500 | tail -${3:-80}; }
export GOGC=60; date +%T

for c in $(git rev-list --reverse HEAD~8..HEAD); do
  git checkout -q $c && git log -1 --format='%h %s'
  go build ./... > /tmp/build.log 2>&1; echo "build $?"; head -20 /tmp/build.log | cut -c1-300
  go vet ./internal/config/ ./internal/settingsfile/ ./internal/engine/ ./internal/api/... ./internal/authz/ ./internal/wiregate/ ./internal/events/... ./internal/assistant/... ./cmd/crewlet/ > /tmp/vet.log 2>&1; echo "vet $?"; head -20 /tmp/vet.log | cut -c1-300
  go test -count=1 ./internal/wiregate ./internal/authz ./internal/adr > /tmp/gate.log 2>&1; echo "gates $?"; grep -E "^(ok|FAIL|---)|_test.go:" /tmp/gate.log | cut -c1-600 | tail -20
  date +%T
done
