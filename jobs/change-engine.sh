set -u
export GOGC=60; date +%T
go vet ./internal/engine/ 2>&1 | grep -v "^#" | head -60; echo "vet done $(date +%T)"
go test -count=1 -timeout 20m ./internal/engine/ -run 'Change|Wrong|Forces|Takes|Tag|Brings|Settings|Order|Restart|Stop|Refusal|Roles|Start|Away|Mode' > /tmp/e.log 2>&1; echo "engine $?"
grep -vE '^(ok|time=|=== )' /tmp/e.log | cut -c1-1500 | head -150; date +%T
