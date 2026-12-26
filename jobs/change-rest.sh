set -u
export GOGC=60; date +%T
go build ./internal/... ./cmd/... 2>&1 | head -60; echo "build done $(date +%T)"
go vet ./internal/config/ ./internal/settingsfile/ ./internal/authz/ ./internal/api/... ./internal/events/... ./internal/wiregate/ ./internal/assistant/... ./cmd/crewlet/ 2>&1 | grep -v "^#" | head -60; echo "vet done $(date +%T)"
go test -count=1 ./internal/authz ./internal/events/... ./internal/api/... ./internal/config ./internal/settingsfile ./internal/wiregate ./internal/assistant/... ./internal/commentgate ./internal/docsgate ./internal/adr > /tmp/r.log 2>&1; echo "rest $?"
grep -vE '^(ok|time=|=== |\?)' /tmp/r.log | cut -c1-1500 | head -150; date +%T
