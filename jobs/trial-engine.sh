set -u
show() { echo "$1: $2"; grep -A70 "WARNING: DATA RACE" /tmp/$1.log | cut -c1-240 | head -90; grep -E "^(ok|FAIL|---|panic)|_test.go:[0-9]+:|^# |: undefined|cannot use|not enough arguments|too many arguments|declared and not used|imported and not used|^\s+--- FAIL" /tmp/$1.log | grep -v "^--- PASS" | cut -c1-1500 | tail -${3:-80}; }
export GOGC=60; date +%T
go test -race -count=1 -timeout 25m -run 'Settings|NodeOrder|AtWork|StopLimit|Away|Stopped|Stops|Down|Fails|Starts|Restart|Node' ./internal/engine > /tmp/engine.log 2>&1; show engine $? 120; date +%T
