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
static/               # static.go embeds dashboard/ and artifacts/. Only the
                      #   kits and older page runtimes in artifacts/ are
                      #   committed: CI rebuilds and diffs it, and refuses a
                      #   commit carrying the rest of the build, the current
                      #   runtime included (`make dashboard-check`).
                      #   protocol/protocol.js is the wire protocol alone, run
                      #   under `node` by internal/e2e/replay.mjs, never embedded
```
