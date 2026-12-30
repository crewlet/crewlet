---
paths:
  - "internal/{statelog,estate,coord,events,queue,engine,worklet,doclet,chatlet,gitlet,usage,search,artifactdata}/**"
  - "internal/*domain/**"
  - "internal/store/schema/**"
  - "internal/sandbox/pending.go"
  - "internal/engineparent/**"
  - ".claude/worktrees/*/internal/{statelog,estate,coord,events,queue,engine,worklet,doclet,chatlet,gitlet,usage,search,artifactdata}/**"
  - ".claude/worktrees/*/internal/*domain/**"
  - ".claude/worktrees/*/internal/store/schema/**"
  - ".claude/worktrees/*/internal/sandbox/pending.go"
  - ".claude/worktrees/*/internal/engineparent/**"
---

# Forward Mechanisms: This Build Is a Good Older Peer to the Next One
An older UNRELEASED build gets no compatibility (`CLAUDE.md`, "Breaking Changes Are Free Until a Tag Ships Them"), but a rolling upgrade mixes builds, so these forward mechanisms stay:
- The event envelope evolves additive-only; an unknown type round-trips losslessly.
- A state-log record this build cannot read whole is deferred, never dropped: every record names the versioned fields it needs (`statelog.RecordFields`). A gate record naming one a node does not read stops that node's applier, so a gate carries only a field its table marks `Gate`, whose writer first waits on `statelog.Readers`: what each data node recorded that it reads (`coord.RecordReads`), before it claimed presence.
- A parked run's unknown keys ride `PendingRun.Extra`.
- A run's standing this build cannot read (an older build wrote the record without its headers) is judged on its record, read whole, never skipped.
- `internal/estate`'s wire rule: a data node refuses a routed request whose arguments or actor hold a key its build does not declare, rather than run it short. The router leaves every input field at its zero off the wire, so only a request that sets a newer field is refused. A read carrying a newer argument is refused the same way, never answered with the argument ignored. An answer a caller carries into another request is read whole or refused.
- An apply refuses only a revision that cannot run.
- A leader's question that the member a leaf is linked to doesn't serve with every answer (`jsapi.ServeEveryAnswer`) goes to the JetStream API's own subject.
- A seat's pause or a conversation's hold for a failure kind this build does not know is kept: only a build that knows the kind lifts it (`internal/engine`'s `failureBasis`).
- A kept box's record names the version it was written as (`sandbox.KeptBox.Version`), and a box whose record a later build wrote is neither taken nor sealed.
- A `coord.ProtocolVersion` bump makes the newer node refuse to claim beside a live lower lease.
- A node whose presence lists a role this build does not know is read by the roles it lists, the known and the unknown; only a list with no known role reads as every role (`placement.FromMeta`).
- Every node says on its status record what its build can do with the work an email starts (`coord.MailStatus.Carries`), also in a company without email. A mail server opens its door only while every live node says at least 1, and a record that says nothing counts as 0, so a node of an older build shuts it.
- A stop of agents' email stops it by standing there: a record this build cannot read whole is a stop all the same, at its version (`coord.EmailStop`).
- What a turn holds of its agent's emails can be a word of a later build (`executorkeep.EmailHeld`). It stays as it was written, whatever the turn reads after that, and the turn is shown to no other turn of the agent.
- What a later build's node says of itself on the record of the nodes away stays on it as it is: every write is of the whole record, so a node judges the entry it writes and keeps every other's unknown keys (`coord.NodeAway.Extra`).
- A node restarted after an upgrade starts the next release from this one: this build's parent and engine run the program installed by then as `crewlet engine`, first with `-check`, over the two pipes of `internal/engineparent`. That command, that flag and what the pipes carry stay as they are, and either side passes over a word it does not know.
- Every data node records which record fields its build reads on each log (`coord.RecordReads`) before it applies a record, and again on any heartbeat that finds the record gone or different. A node with no record has not said, never that it reads nothing newer, so a writer that asks waits for it.
- Every node records the capture stamp version it asks again whole (`coord.CaptureStampRecord`) durably, before it claims presence, and a take keeps media apart (version 1), or a session at the kept bound (version 2, `sandbox.KeptStampVersion`), only once every live node and every recorded one says that version. While a reader says N-1, a v(N-1) reader's take, takeover and standby figures bound every gated vN figure (`sandbox.TestAGatedTakeStaysWithinEveryFigureAVersionOneReaderHoldsItTo`).
- A run's capture stamp holding keys this build cannot ask its record again with (`SessionCapture.Extra`) is never asked short nor refused unasked: it is settled off the turn's row on the executor log, landed where the row names it, refused only where the row does not and its object is past the log's record window, otherwise left for the build that wrote it.
