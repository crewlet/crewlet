---
paths:
  - "{dashboard,static}/**"
  - "internal/clientsource/**"
  - "internal/e2e/replay.mjs"
  - ".claude/worktrees/*/{dashboard,static}/**"
  - ".claude/worktrees/*/internal/clientsource/**"
  - ".claude/worktrees/*/internal/e2e/replay.mjs"
---

# The Dashboard
```
dashboard/            # src/contract/ is the ONE home of every declaration an
                      #   engine test reads (clientsource). Its Vitest suites sit
                      #   beside the modules they cover (`make dashboard-test`).
                      #   `go build ./...` needs no Node: without a build the
                      #   engine serves a page saying so
static/               # static.go embeds dashboard/ and artifacts/. Only
                      #   artifacts/ is committed: CI rebuilds and diffs it, and
                      #   refuses a commit carrying the other two trees' build
                      #   (`make dashboard-check`).
                      #   protocol/protocol.js is the wire protocol alone, run
                      #   under `node` by internal/e2e/replay.mjs, never embedded
```
