set -u
show() { echo "$1: $2"; grep -E "^(ok|FAIL|---|panic)|_test.go:[0-9]+:|^# |: undefined|cannot use|not enough arguments|too many arguments|declared and not used|imported and not used|^\s+--- FAIL|WARNING: DATA RACE" /tmp/$1.log | grep -v "^--- PASS" | cut -c1-1500 | tail -${3:-80}; }
export GOGC=60; date +%T

go vet ./internal/settingsfile ./internal/config ./internal/engineparent ./internal/engine ./internal/api/... ./internal/assistant/... ./cmd/crewlet ./internal/e2e 2>&1 | grep -v '^#' | cut -c1-400 | head -80; echo "vet ${PIPESTATUS[0]}"
date +%T
go test -count=1 ./internal/settingsfile ./internal/config ./internal/engineparent > /tmp/small.log 2>&1; show small $?
go test -race -count=3 ./internal/settingsfile ./internal/engineparent > /tmp/race.log 2>&1; show race $?
go test -count=1 ./internal/api ./internal/api/httpjson ./internal/assistant/catalog > /tmp/api.log 2>&1; show api $?
date +%T
