set -u
say() { grep -vE '^20[0-9-]+ [0-9:.]+ +(DEBUG|INFO|WARN|ERROR)|level=' "$1" | grep -E -- '^ *--- FAIL|_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: |^panic|DATA RACE|^FAIL|^ok|^# ' | cut -c1-500 | head -${2:-120}; awk '/^panic|^fatal error/{p=60} p>0{print substr($0,1,220); p--}' "$1" | head -60; }
P=$(go run ./internal/solo/partition gates | tr '\n' ' '); echo "gates: $P" | cut -c1-1500
go test -count=1 -timeout 35m $P > /tmp/t.log 2>&1; X=$?
echo "exit $X $(date +%T)"; say /tmp/t.log 200
exit $X
