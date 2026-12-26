set -u
export GOGC=60; date +%T
go build ./internal/... ./cmd/... 2>&1 | head -60; echo "build done $(date +%T)"
go vet ./internal/config/ ./internal/settingsfile/ ./internal/engine/ ./internal/authz/ ./internal/api/... ./internal/events/... ./internal/wiregate/ ./internal/assistant/... ./cmd/crewlet/ 2>&1 | grep -v "^#" | head -60; echo "vet done $(date +%T)"
go test -count=1 ./internal/authz ./internal/events/types ./internal/api/httpjson ./internal/api/configapi ./internal/config ./internal/settingsfile 2>&1 | grep -v "^ok" | cut -c1-900 | tail -80; date +%T
