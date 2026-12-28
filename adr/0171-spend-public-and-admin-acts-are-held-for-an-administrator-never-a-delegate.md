# ADR-0171: Spend, public and admin acts are held for an administrator, never a delegate

- **Status:** accepted
- **Authority:** `internal/growth`
- **Enforced-by:**
  - `internal/delegated.TestTheGrowthActsAreNeverDelegated`
  - `internal/config.TestADelegateIsAnAgentThatCannotRequestWhatItDecides`
  - `internal/authz.TestAGrowthActIsAnsweredByAnAdministratorInPerson`
  - `internal/agent/builtin.TestAGrowthSpendOrAdminCallIsHeldForAnAdministrator`
  - `internal/agent/builtin.TestAnApprovedGrowthCallIsMadeOnlyOnWhatWasApproved`
  - `internal/agent/builtin.TestAGrowthWriteIsMadeOnlyWithinItsToolsClass`
  - `internal/engine.TestAGrowthActLapsesADayAfterItWasHeld`
  - `internal/api/mcpapi.TestALapsedGrowthActTakesDenyAlone`
  - `internal/sandbox.TestALapsedGrowthActIsNeverAllowed`
  - `internal/spendguard.TestTheTwinKeepsTheSpendContract`
  - `internal/spendguard.TestAnApplyReadsAndAppliesInsideTheLease`
  - `internal/agent/builtin.TestAHeldGrowthCallsAskIsRecordedOnceItIsHeld`
  - `internal/accessdomain.TestAGrowthActHoldsOneAnswerAndOneOutcome`
  - `internal/googlegrowth.TestTwoAppliesOnOneTargetMakeOneCall`
  - `internal/googlegrowth.TestAHeldCallsAnswerIsRecordedBeforeItActs`
  - `internal/agent/builtin.TestAModulesCallIsHeldForAnAdministrator`
  - `internal/agent/builtin.TestAnAllowedCallIsMadeAsItWasRead`
  - `internal/agent/builtin.TestAnAllowedCallThatChangedIsNotMade`
  - `internal/module/plan.TestAnAllowedCallIsKnownByWhatItSends`
  - `internal/module/call.TestWhatIsDrawnIsWhatIsSent`
  - `internal/module/ask.TestAPlanNobodyCouldAllowIsNone`
  - `internal/agent/builtin.TestAPlannedCallIsHeldForWhatItIs`
  - `internal/agent/builtin.TestAnAllowedPlanIsMadeUnderItsAccountsLease`
  - `internal/agent/builtin.TestAPlanThatMovedIsNotMade`
  - `internal/engine.TestAProgramsPlanIsSentAsItWasAllowed`
  - `internal/module.TestSpendingThatNothingLimitsIsRefused`
  - `internal/module/ask.TestMoneyThatNoLimitCouldHoldIsNoPlan`
  - `internal/module/plan.TestAnAllowedSpendMayAddLessAndNeverMore`
  - `internal/agent/builtin.TestNobodyIsAskedToSpendPastTheCaps`
  - `internal/agent/builtin.TestTheSecondOfTwoAllowedRaisesIsHeldToWhatTheFirstLeft`
  - `internal/engine.TestWhatACallSpendsIsHeldToTheCompanysCaps`
- **Tag-status:** unreleased

## The decision

**A growth integration's call that starts or raises spend, publishes to
customers, or manages the vendor account (its users, access, keys, billing
setup and policies, or an irreversible change) is a held call, answered Allow
once or Deny by a person holding admin, present, at a fresh step-up.** It is
the ssh_operate held call (ADR-0077) with approvers `admin`: never the seat's
lead, a person a list names, a delegate, a machine credential or the
assistant. Its acts, `spend`, `public_post` and `account_admin`, are never
delegable, and the document refuses a delegated-decisions rule naming one. A
block's `approvers` only route the question. The approval binds the digest of
the exact vendor operation and of the target's before-state; the call is made
once, under the account's apply lease, only while both hold, and lapses
unanswered after a day, after which it takes Deny alone. Every write is
classed against its target as it reads now before it is made or asked, and
one coming to more than its tool's class is refused, so no lesser tool
reaches a held act. Spend also passes `internal/spendguard` at the ask and
again at the apply; a cost the vendor names no amount for, which no cap could
hold (Google Analytics' BigQuery exports), is admin rather than spend. Pausing and lowering are operate: made at once and
recorded, since a brake must not wait on a step-up and its undo is a decision.
The access log records every step: an operate call made, and a held call's
ask, its one answer and its one outcome.

**So is a call of an installed module's tool whose definition says `asks`**,
with one of the three acts. Its approval binds the plan of the call: the exact
requests and, where the module's program makes them, every word it has for
them (the values before and after, a text somebody will read) and the facts it
went by. The plan is made as the agent asks, which is what the administrator
reads, and again once they allowed it, a program's under the account's apply
lease; where the two differ, or the module's version does, nothing is sent.
Which of its tools ask is the module's own word, and so is what a program says
of one call, up to the act its tool names: one that comes to more is refused,
and one that comes to operate is made at once. Whoever installs the module is
told of each such tool, and again where an update has one ask about fewer calls.

**What such a call spends passes the same guard, at the same two moments**, against
the caps the company set for the account under the connection. What it adds to a day
and what the day holds are the program's word, as all it says of a call is: the
engine never reads the vendor's budgets itself. The approval binds the currency and
what the call may add at most, and not the day it found, which other work in the
account moves meanwhile: after the yes the guard judges the new figures. A request
written in the file names no amount, so a tool that spends is a program's.

## Why the obvious alternative is wrong

A delegate, or a lead by position, deciding money or what customers read would
let one model approve another's spend, and the rubber-stamping ADR-0125
measured on merges is the same failure with money in it. Classing a pause as a
decision too would hold the brake on runaway spend behind a step-up.

## What this does not decide

The caps' values, which a company sets per account, or what a product shows
on its card; each product's docs page says that.
