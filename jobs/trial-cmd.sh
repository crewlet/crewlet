set -u
show() { echo "$1: $2"; grep -E "^(ok|FAIL|---|panic)|_test.go:[0-9]+:|^# |: undefined|cannot use|not enough arguments|too many arguments|declared and not used|imported and not used|^\s+--- FAIL|WARNING: DATA RACE" /tmp/$1.log | grep -v "^--- PASS" | cut -c1-1500 | tail -${3:-80}; }
export GOGC=60; date +%T

go test -race -count=1 -timeout 20m -v ./cmd/crewlet > /tmp/cmd.log 2>&1; show cmd $? 120; grep -cE "^--- PASS" /tmp/cmd.log
date +%T
