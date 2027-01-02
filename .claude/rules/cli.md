---
paths:
  - "cmd/**"
  - "internal/api/**"
  - ".claude/worktrees/*/cmd/**"
  - ".claude/worktrees/*/internal/api/**"
---

# The Binary and Its Commands
```
cmd/crewlet/          # Its commands: run / engine / caretaker / join / validate / schema /
                      #   migrate / budgets / backup / restore / retention / worklet / objects /
                      #   fleet / feeds / email / doctor / seats / artifacts / chatlet / secrets /
                      #   config / module / knowledge / iam / llm / assistant / gitlet, and
                      #   mcp-relay and job-supervisor (started by a seat's coding harness and by a
                      #   direct box, not by a person)
```

**`crewlet run` starts `crewlet engine` and stays beside it** (`internal/engineparent`). The parent reads no configuration, opens nothing and says nothing: what a node does is the engine's. A test that runs a node in its own process calls `engine`. While the engine can't run or is stopped, the parent has `crewlet caretaker` answer at the node's addresses: it opens no store and no broker.

**A CLI command that talks to a running node authenticates with `CREWLET_API_TOKEN` only.**
- Never a flag: a token argument lands in shell history and `ps`, so `-token` is an unknown flag.
- Never Tier A's token list: that is what a node accepts, not a wallet for the harness.
- The one exception is `iam token -login`: it signs in as the caller for that one request to mint their own token, then signs out. The password and any second-factor code are read from the terminal or piped lines, never a flag.
- `crewlet join` carries no token but a code, as an argument: one machine's, for an hour, and it opens nothing before a person has let that machine in (`internal/nodejoin`). The dashboard shows it as part of a line to paste.
- `crewlet mcp-relay` is not an exception, because it is no client of a node's API: it is the stdio end of a seat's tool session, started by a harness and carrying no credential. The engine's own `0700` socket directory admits it.
- A cookie write states `api.external_url`'s origin; a bearer write states none.
