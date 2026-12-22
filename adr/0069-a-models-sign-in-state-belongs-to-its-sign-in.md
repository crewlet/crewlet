# ADR-0069: A model's sign-in state belongs to its sign-in

- **Status:** accepted
- **Authority:** `internal/providers/llm/harness`
- **Enforced-by:**
  - `internal/providers/llm/harness.TestASitOutFollowsTheSignInAcrossAnApply`
  - `internal/providers/llm/harness.TestANewCredentialUnderTheSameNameStartsClean`
  - `internal/providers/llm/harness.TestEntriesOnOneSignInSitOutTogether`
  - `internal/providers/llm/harness.TestAModelScopedLimitHoldsOnlyThatModel`
  - `internal/providers/llm/harness.TestARefreshWriteBackKeepsTheSignIn`
  - `internal/providers/llm/harness.TestASignInIDIsComparableOnlyUnderOneKey`
  - `internal/providers/llm/harness.TestASweepKeepsAWindowInForce`
  - `internal/providers/llm/harness.TestAClearEndsOnlyWhatWasReportedBeforeIt`
  - `internal/providers/llm/harness.TestARefusedSignInIsTheSignInsLastFailure`
  - `internal/providers/llm/harness.TestALimitIsDatedAndNamedByTheHarnessEvent`
  - `internal/providers/llm/harness.TestARefusedSignInIsReadFromTheHarnessFields`
  - `internal/providers/llm/harness.TestEveryChildIsHandedTheEnginesZone`
  - `internal/engine.TestAnApplyKeepsASpentPlanSpent`
  - `internal/engine.TestARunningNodesApplyKeepsTheSignInsSitOut`
  - `internal/providers/llm/harness.TestAnEnvSignInIsOneSignInPerPlaceItReaches`
  - `internal/secrets.TestADerivedKeyIsTheFleetsOnePerPurpose`
  - `internal/engine.TestEachEntrysRowIsItsSignInsStateOnThisNode`
  - `internal/engine.TestARetryClearsEveryNodesSitOut`
  - `internal/engine.TestARunRefusedAfterARotationIsRelaunchedOnce`
  - `internal/engine.TestAModelsConditionIsTheFleetsStatusRecords`
  - `internal/engine.TestAFleetSitOutIsReadOffALivePeersRecord`
  - `internal/api/llmapi.TestACredentialClearsOnlyWhatThisNodesLiveRecordSatOut`
  - `internal/statelog.TestModelAlarmsFireAtTheOwnersThresholds`
  - `internal/providers/llm/harness.TestALimitOnAModelNobodyListedHoldsThatModelAlone`
  - `internal/providers/llm/harness.TestARefusalNamesTheWindowItSpent`
- **Measured:** on Claude Code 2.1.312 (2026-10-28), every `-p --output-format stream-json` run writes a `rate_limit_event` whose `rate_limit_info` carries `status` (`allowed`, `allowed_warning`, `rejected`), `resetsAt` in epoch seconds and `rateLimitType` (`five_hour`, `seven_day`); a refused key or token ends in a result event with `api_error_status: 401`, and a refused token is first retried in `system` `api_retry` events naming `error: authentication_failed`. On Codex 0.150.1, `exec --json` writes no rate-limit event (its `rate_limits` are in the session rollout only, which a plain call's `--ephemeral` never writes), and its limit sentence names the reset as a local time with no zone (`%-I:%M %p`, or `%b %-d<st|nd|rd|th>, %Y %-I:%M %p` on another day).
- **Cost-when-tried:** the sit-out was a field of the provider, and every apply rebuilds every provider, so the first fix copied it to a rebuilt entry whose config spec was `reflect.DeepEqual` to its predecessor's (`carrySitOuts`). A spec holds `${VAR}` names, not values, so it read the wrong thing both ways: a new token stored under the same name stayed benched for up to an hour (`maxLimitBench`) on a credential nobody had refused, while an edit to the entry's timeout dropped a sit-out the vendor still held and the node's seats each spent a process relearning it. Entries on one token learned one plan-wide limit separately, one launch each. Separately, a claude-code entry signed in through its `env` (Bedrock, Vertex, Foundry, a gateway's `ANTHROPIC_AUTH_TOKEN`) read as having no sign-in, which held the assistant off it, and under the default mode it was still handed the plan token, into its box too, where the cloud switch outranks it and it was never used.
- **Tag-status:** unreleased

## The decision

**What the vendor said about an account is kept per account, not per entry.**
Each coding-CLI entry computes a sign-in identity, `SignInID`: an HMAC of its
CLI, its auth mode and every credential its CLI is handed (read off the very
environment a call is given) with where they reach (the profile's
`identity_env`: a cloud region, a project, a gateway's address), or, for a login kept in files, of that login's
install record, which moves only when a login is installed and never when the
CLI refreshes its token. A node keeps one registry, `harness.Plans`, created
at boot and handed to every revision's build; an entry reads and writes the
`Plan` of its sign-in. A rebuilt entry on the same account finds the window its
predecessor was sitting out; a new credential is a new id and a clean plan.
`carrySitOuts` is gone.

**Entries on one sign-in pause together on a plan-wide limit; a model's own
limit holds that model only.** A report whose window is `model` ("Opus limit",
`seven_day_opus`) is kept under the model argument the CLI was given, and an
entry on another model on the same plan still answers. The readiness verdict
and the last answer and refusal are the sign-in's too.

**The id is keyed by the fleet, not the process.** The key is derived from the
keyring's active key with HKDF (`secrets.Keyring.Derive`, info
`crewlet/llm-sign-in-id/v1`), so every node and every restart computes one id
for one credential, which lets a run's row name the sign-in it launched with,
and nobody without the keyring can test a guessed credential against an id. A
keyring rotation changes every id, so every sit-out starts clean once: bounded,
and accepted.

**A limit is named and dated from the CLI's fields first.** A refused sign-in
reported in fields (`auth_events`) is read before anything else, in a run the
CLI reported failed; a limit, once recognised, takes its reset and window from
the last `limit_reports` entry whose window is reached, then from the sentence's own
reset and wording (`limit_windows`), then `unknown`. A time with no zone is
read in the zone the engine handed the CLI: every child and every box is
handed an explicit `TZ` (the engine's own, else UTC).

**`auth.mode: env` signs a CLI in with the entry's env alone.** Neither the
token nor the key variable reaches the CLI, no login is seeded, and the profile
names which env variables sign it in (`sign_in_env`).

**What a node knows of its models rides its status record** (as amended
below; it rode the heartbeat first). Each node publishes one row per entry
(`coord.NodeStatusRecord.Models`): the first
twelve hex characters of the sign-in id (never the whole), the route it signs
in by, the window it sits out, its last answer and last refusal, the seats it
holds parked on a chain naming the entry, and what the CLI says of a login kept
on its disk. A reader joins every node's rows, as `mcp_servers_status` does; a
node that did not report is a column of its own, never a row of zeros.

**Retry and clear are an ask every node applies once.** A person's "retry
now" or "clear" is one `llm_retry` record per entry in the coordination store,
naming its ask; the latest write stands. Every node watches the class and, on
an ask it has not applied, clears the entry's sign-in of the windows reported
before the ask, the instant it heard the record less the record's age on the
store's clock (ADR-0210), then fires every provider-park probe whose chain
names it. A report after the ask stands, so a late or post-restart delivery
clears what an on-time one would, and a repeated one nothing more. "Retry now"
writes the record only after one probe call answered.

**A run refused on a replaced sign-in is carried on once.** A launch stamps the
sign-in id its CLI was handed on the run's row (`LaunchRecord.SignInID`). A run
that ends refused on an id that is no longer its entry's is relaunched for the
same round, in its box, continuing its session, with the new credential every
launch takes; the relaunch is marked (`FollowUpSignInReplaced`), and a marked
run refused again is an ordinary failure.

**The model alarms are the alarm table's, at the owner's fixed thresholds.**
A credential's computed expiry at thirty days and seven, a refused sign-in, and
a limit that turns into `llm_limit_waiting` once a seat has waited fifteen
minutes, each per entry, evaluated by every data node from the same fleet-wide
inputs.

## Rejected

- **A per-process fingerprint.** Cheaper, and meaningless the moment a run's
  row is compared on another node or after a restart.
- **A plain hash of the credential.** Comparable, and a dictionary test away
  from the credential for anybody who reads a heartbeat.
- **Keying the sit-out by the entry's spec**, which is what was tried; see
  Cost-when-tried.
- **Reading the reset from Codex's rollout file.** It is written only by a run
  with tools, never by a plain call, and its sentence carries the reset
  already; the engine pins the zone instead.
- **Claude Code's `apiKeyHelper` to reach a running process with a rotated
  key.** It carries no OAuth token, and the engine runs Claude with
  `--setting-sources ""`: one mode of one CLI, where the relaunch covers every
  mode of every runner.
- **Asking each node for its models' state (a fan-out).** Every answer would
  be partial on a slow node, and every node writes its rows on its status
  record anyway.

## Amendment: the rows ride the node's status record

The model rows left the presence lease with the other rows that grow with a
company's configuration: each node's MCP and runner rows and its infra summary
(crewlet/crewlet#1035, ADR-0142's amendment). The presence is rewritten on
every beat and is what placement and liveness read; a row per configured entry
re-sent on every beat had no place on it.

**They are part of the node's status record** (`coord.NodeStatusRecord`): one
record per node in a bucket aged at the apply status's freshness, written by
the engine's own loop when a row moves (each entry's last answer aside, which
moves on every call), as the presence is claimed at a new epoch, and at least
every reconcile interval. A sit-out still reaches every reader within a renew
period. A last answer is at most a reconcile interval stale.

**A reader counts a node's rows only while it holds its presence at the epoch
the record was written under** (`coord.LiveNodeStatuses`): the Models page, a
peer's retry (`fleetSitsOut`), a credential write's clear on this node
(`sittingOutHere`) and the model alarms. A node that restarted is a column of
its own until it writes again, never its earlier incarnation's sit-outs.

Everything else above stands.

## Amendment: the vendor names the models a limit is of

**The engine lists no model.** The profile named Opus's and Sonnet's windows, so
the limit the vendor gave its next model read as `unknown`, which holds every
entry on the sign-in until it lifts. A limit on some models alone is read by its
shape instead: an event's name that goes on after a plan-wide window's
(`seven_day`, then `_opus`), and a sentence's words between "hit your" and
"limit".

**The name is kept as the vendor writes it, beside the model argument it
holds** (`SitOut.Of`). It need not be a model's: Claude Code 2.1.355 reports
Fable's spent week as `seven_day_overage_included` and says "You've hit your
Fable limit" (measured against a stand-in for the vendor's API). So which of a
sign-in's windows is sat out is told by that name, and by the entry's model only
where the report gave none.

A sign-in keeps at most eight windows, those of the whole plan always among
them, since nothing else bounds what a vendor may name.
