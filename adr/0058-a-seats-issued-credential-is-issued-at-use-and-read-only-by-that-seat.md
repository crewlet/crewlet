# ADR-0058: A seat's issued credential is issued at use, and only that seat's reads are answered with it

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/engine.TestEveryIssuerMeetsTheContract`
  - `internal/engine.TestTwoIssuersOnOneSeatAreOneResolution`
  - `internal/engine.TestABoxAndAToolCallShareOneCredential`
  - `internal/engine.TestAModulesCredentialIsAskedForByItsOwnLife`
  - `internal/engine.TestASwitchedOffIntegrationKeepsNoTokensFile`
  - `internal/engine.TestRenewalArmsAtTheEarliestRenewTime`
  - `internal/engine.TestTokenFilesAreRefreshedPerVariable`
  - `internal/engine.TestATokenThePollRenewsIsRecordedBeforeItIsWritten`
  - `internal/engine.TestASettlingIssuersToolGoesLiveOnTheNextRetry`
- **Cost-when-tried:** at a code host the agents' own apps were created, installed and scoped to a tier, and then used for one thing: reading who had commented on a thread. Every push, pull request and review an agent made went through a personal access token in `role.sandbox.env`, so a company needed one account there per agent, the tiers bounded nothing an agent wrote, and two seats sharing one account were routed as one.
- **Tag-status:** unreleased

## The decision

**A credential an app issues for a while, under an identity of the agent's own,
is issued by the engine when a value naming it is read, and never sealed.** A
Google Cloud service account's access token is one, and what the program of an
installed module has its app issue. It is named as a `${VAR}` of the seat's
own, wherever a seat's own credentials are read: its tool servers' `mcp_env`,
its coding box's environment and files, which the integration fills itself
([ADR-0102](0102-an-integration-puts-its-agents-own-credential-in-the-agents-box.md)),
and the servers rendered into that box. It is held in memory for as long as it
has life left for the reader asking. An issue the app refuses is held too, for
a wait, and every reader meets the held answer until the wait ends: a refusal
that lasts until a person acts at the app costs one request a wait, however
many tool servers, launches, running boxes and deliveries read the credential.

**Only the seat's own resolution answers it.** Each of those reads goes
through `Engine.seatResolver`, which lays one source for that seat in front of
the company's chain. Another seat naming the variable, and every shared server,
reads a chain in which it does not exist.

**What holds a credential is renewed before the credential runs short.** A
seat's tool servers are passed again before then and restarted with a fresh
one. An executor's environment is issued one with the most life left, and the
completion poll rewrites every setup file whose whole body names the credential
whenever the one behind it is renewed. So does the launch of a job that
continues in its turn's kept box, before the job starts: that box runs no
setup, and no poll reached it while it was paused. So a credential helper
reading that file never reads an expired one.

**Nothing is issued while the integration is off.** Switching it off is how an
operator stops every credential the engine hands out for it.

## Why the obvious alternative is wrong

The obvious shape is the one every other integration uses: a provisioning
pass that seals each seat's credential into the secret store under the
variable the seat points at. For a credential that lives an hour that is a live
one written to every node and every backup, rewritten every forty
minutes per seat, each write re-activating the company to spread a value any
node holding the key can have issued for itself. And it still would not reach a
running box, whose environment was fixed when it started.

The second obvious shape is a company-wide source answering every seat's
variable. It is shorter, and it lets any seat's configuration name another
agent's identity and act as it. The seat's own resolution makes that
impossible to write rather than something a validation rule has to catch.

## What this does not decide

How the agent's identity at the app is made and recorded, which is the setup
flow's and the reconcile's. And whether an in-box tool server that outlives its
credential is restarted: it is not, and that limit is documented where the
in-box servers are.
