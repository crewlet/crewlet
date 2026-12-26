set -u
export GOGC=60; date +%T
go vet ./internal/api/ ./internal/wiregate/ ./internal/assistant/catalog/ 2>&1 | grep -v "^#" | head -60; echo "vet done $(date +%T)"
go test -count=1 -timeout 20m ./internal/api/ ./internal/api/httpjson ./internal/wiregate ./internal/assistant/... ./internal/authz ./internal/docsgate ./internal/commentgate ./internal/wordsgate ./internal/adr ./internal/docslinks > /tmp/a.log 2>&1; echo "api $?"
cat /tmp/a.log | grep -vE '^(ok|time=|=== |\?|[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9:.]+ +(INFO|WARN|ERROR|DEBUG) )' | cut -c1-1800 | head -170; date +%T
