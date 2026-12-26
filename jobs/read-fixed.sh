set -u
show() { echo "$1: $2"; grep -E "^(ok|FAIL|---|panic)|_test.go:[0-9]+:|^# |: undefined|cannot use|not enough arguments|too many arguments|declared and not used|imported and not used|^\s+--- FAIL|WARNING: DATA RACE" /tmp/$1.log | grep -v "^--- PASS" | cut -c1-1500 | tail -${3:-80}; }
export GOGC=60; date +%T

go test -count=1 -run 'Settings|AskCrewlet' ./internal/api > /tmp/api.log 2>&1; show api $?
go test -count=1 -run 'Settings' ./internal/engine > /tmp/engine.log 2>&1; show engine $?
go test -count=1 -timeout 14m -run 'Settings|NodeOrder|Cluster' ./internal/e2e > /tmp/e2e.log 2>&1; show e2e $?
date +%T
