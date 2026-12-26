set -u
export GOGC=60; date +%T
go vet ./cmd/crewlet/ 2>&1 | grep -v "^#" | head -60; echo "vet done $(date +%T)"
go test -count=1 -timeout 20m ./cmd/crewlet/ -run 'Setting|Change|Hand|Terminal|Fleet|Node|Usage|Command' > /tmp/c.log 2>&1; echo "cli $?"
cat /tmp/c.log | grep -vE '^(ok|time=|=== |\?|[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9:.]+ +(INFO|WARN|ERROR|DEBUG) )' | cut -c1-1800 | head -170; date +%T
