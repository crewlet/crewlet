# ADR-0125: A delegate decides a request only within rules the engine enforces

- **Status:** accepted
- **Authority:** `internal/delegated`
- **Enforced-by:**
  - `internal/delegated.TestAPanelAllowsOnlyWhenEveryDelegateAllows`
  - `internal/delegated.TestALowConfidenceAlwaysEscalates`
  - `internal/delegated.TestOneDecisionInNIsSpotChecked`
  - `internal/config.TestADelegateIsAnAgentThatCannotRequestWhatItDecides`
  - `internal/config.TestAPanelRunsOnTwoModels`
  - `internal/config.TestAnEscalationNamesAPerson`
  - `internal/ssh.TestTheAlwaysEscalateListCatchesEveryClass`
  - `internal/agent/builtin.TestADelegateNeverDecidesARequestItMadeOrLeads`
  - `internal/agent/builtin.TestAnAlwaysEscalateRequestReachesPeopleWhateverTheDelegateSays`
  - `internal/agent/builtin.TestADelegatesAllowsStopAtTheirHourlyCaps`
  - `internal/agent/builtin.TestADelegatesHourlyCapsAreTheCompanys`
  - `internal/config.TestADelegatedLimitIsTheDocumentsWithinItsRange`
  - `internal/agent/builtin.TestARequestOnASensitiveItemReachesPeople`
  - `internal/agent/builtin.TestAVerdictActsOnlyOnTheRequestItWasShown`
  - `internal/agent/builtin.TestADelegatesCodeSaysNothingOfTheCall`
  - `internal/agent/builtin.TestAVerdictActsOnlyOnceRecorded`
  - `internal/agent/builtin.TestWordsInsideARequestChangeNoEnforcedOutcome`
  - `internal/agent/builtin.TestAnApprovalAtTheDecisionRunsOnlyTheExactCall`
  - `internal/worklet.TestOnlyAnApproverChoosesAnActsApprovingOption`
  - `internal/engine.TestADelegatedRequestReachesPeopleAtItsDeadline`
  - `internal/engine.TestTurningDelegationOffReturnsEveryRequestToPeople`
  - `internal/api/queries.TestADelegatedCallIsPutToNobodyUntilEscalated`
  - `internal/delegated.TestEveryPathClassCatchesItsConventionalPlaces`
  - `internal/agent/builtin.TestAMergeIsAllowedOnlyWhereGitHubShowsEveryCondition`
  - `internal/agent/builtin.TestADeployIsAllowedOnlyWhereItsChangesMergedAndItsCommitIsGreen`
  - `internal/agent/builtin.TestAGitletMergeIsHeldToItsTargetsGate`
  - `internal/agent/builtin.TestAnApprovedMergeMergesExactlyItsHeadAsTheSeat`
  - `internal/agent/builtin.TestADeployApprovalIsExactlyWhatWasAsked`
  - `internal/config.TestAMergeRuleAddsOnlyPathGlobsItCanMatch`
  - `internal/engine.TestADelegatesOwnRequestReachesPeopleAtOnce`
  - `internal/codehost.TestADeclaredCheckPassesOnlyAsOneSomebodyRan`
  - `internal/config.TestARuleRequiresChecksOnlyOfABranchItReleases`
  - `internal/agent/builtin.TestAFreePlanReleaseStandsOnTheChecksItsRuleDeclares`
  - `internal/codehost.TestADeclaredCheckPassesOnlyAsOneSomebodyRan`
  - `internal/delegated.TestASubjectIsWhatARequestDecidesNeverItsWording`
  - `internal/sandbox.TestAHeldCallIsOpenFromItsRecordingToItsAnswer`
  - `internal/sandbox.TestAHeldCallIsInFlightUntilItsAnswerIsCarriedOut`
  - `internal/agent/builtin.TestARepeatAskJoinsTheRequestStillOpen`
  - `internal/agent/builtin.TestARepeatAskJoinsTheRequestBeingCarriedOut`
  - `internal/agent/builtin.TestAMergeWhosePullRequestAlreadyMergedIsSaidToBeDone`
  - `internal/engine.TestAMergeAlreadyMadeIsAnsweredWithoutWakingItsDelegate`
  - `internal/agent/builtin.TestAnAskThatDiffersInSubstanceIsItsOwnRequest`
  - `internal/agent/builtin.TestAnAskAfterItsRequestWasDecidedIsANewRequest`
  - `internal/agent/builtin.TestAnAskWhoseOpenRequestsCannotBeReadHoldsNothing`
  - `internal/agent/builtin.TestTwoTurnsAskingAtOnceComeToOneRequest`
  - `internal/agent/builtin.TestADecisionOnACommandShowsAllThatItApproves`
  - `internal/agent/builtin.TestWhatADecisionCannotShowWholeIsNotAskedOnTheItem`
  - `internal/unseen.TestATextThatConcealsSomethingIsKnown`
  - `internal/worklet.TestAQuestionThatCarriesAnActIsNeverRewritten`
  - `internal/worklet.TestAnAskRowSaysThatItCarriesAnAct`
  - the dashboard's `src/components/AskReview.test.tsx` (the approving option is sent from under the whole question)
  - the dashboard's `src/components/ExactText.layout.test.tsx` (a command that says something else looks different)
  - `internal/assistant/catalog.TestTheOptionThatApprovesAnActStaysWithThePerson`
- **Measured:** in one company over a month, the person answering one agent's requests took its recommendation on 90 of 95, and another agent's on 31 of 32 (the advisor's `approval.rubber_stamp`). Each was a merge, a deploy or a server command waiting in the Inbox.
- **Tag-status:** unreleased

## The decision

**A request that waits on a person may be decided by an agent seat the
company names, and only within rules the engine enforces.** Every held call
and every work item ask carries its act, set by the engine from the structured
data that made it, never read out of prose: `ssh_operate` for an agent's
held SSH operate command and for the decision `ask_to_operate` composes for
one exact command, `pr_merge` for a held `ask_to_merge` (one change at exactly
the head the agent read), `deploy` for a held `ask_to_deploy` (one commit
holding merged changes, to an environment, with a rollback), and `other` for
everything else, which is never delegated.
The company document's `delegated_decisions` block, off unless enabled, names
per rule the kinds it delegates, one delegate seat or a panel of two on
different first LLM entries, the people an escalation is put to, and a
spot-check rate, and for a merge or a deploy the rule's own always-escalate
paths. A delegate is an agent seat (for `ssh_operate`, one that holds no SSH
access); a request a delegate made itself goes to people the moment it is
held, since any agent may ask for a merge or a deploy. A rule names at least
one person to escalate to.

A request of a delegated kind goes to its delegates first, as a
`delegated_review` wake whose brief is read where the request waits (a held
call's sealed arguments, never the stream) and fences the requester's words
as data. It is put to nobody's Inbox until escalated. A delegate answers with
`review_delegated` (`allow`, `escalate` or `deny`, a confidence, its reason
and findings, and the code its brief gives, which binds the verdict to the exact
request shown). The code is random and the arguments sealed under a held call
never change, so it binds as a digest of them would, and it tells whoever reads
the delegate's turn nothing of them. Only an escalate goes without it: people
read the request whole. The engine then decides, not the model:

- **Low confidence escalates**, and so does a panel's disagreement; a panel
  allows only when both delegates allow.
- **An allow escalates instead** where the delegate made, asked for, handed
  on or leads the request; where the request's work item is labelled
  security, privacy or legal; where the kind's always-escalate rules match
  (for `ssh_operate`, `internal/ssh`'s list: SSH configuration, sudoers,
  accounts and passwords, keys, Crewlet's gate, the certificate authority,
  firewalls, secrets, data deletion, Crewlet's own company document and
  budgets, downloads or decoded text piped into a shell, hidden text, and
  logging and auditing, extended only by adding patterns; for `pr_merge` and
  `deploy`, `internal/delegated`'s paths: CI pipelines, owners files, secret
  files, access policies, infrastructure, migrations and Crewlet company
  documents, extended by the rule's `always_escalate_paths`); where the
  kind's own conditions, read from the code host when the verdict is given,
  do not hold (for a merge: the head asked about, open, every check its
  target requires and every check the rule's `required_checks` names for
  that repository and branch passed on that head, mergeable, its target's
  own gate otherwise met, and an approving review of that head by somebody
  other than its authors and the requester; for a deploy: every change
  merged into one branch, the commit holding each and on that branch, and
  every check the branch requires and the rule names for it passed on the
  commit; a target that requires none and names none fails it), or cannot be
  read; and past
  the company's `allows_per_hour` allows per kind and delegate, or
  `server_allows_per_hour` per server, in one clock hour (`delegated.Limits`),
  counted fleet-wide and failing closed.
- **Every verdict is recorded in the access log before it acts**, and a
  verdict the log does not hold never acts.
- **An allow carries out what a person's approval would**, through the same
  path: for `ssh_operate`, the answer a person's Allow once gives, the
  five-minute certificate bound to the exact command and the host as shown;
  for `pr_merge`, the engine's merge of exactly that head as the requesting
  seat (Gitlet's gate still decides it, and a module's code host is
  given the head's commit); for `deploy`, the approval handed back to the run, since the
  engine has no deploy path of its own.
  The answer is marked as decided under delegation and its rule.
- **A request no delegate answered within the company's `deadline_seconds` goes to people**,
  and so does every request once the rule is off or its delegates changed;
  a turned-off rule shows its requests to people on the next read.

What people keep: escalations with the delegates' answers first, a digest of
what was decided for them each day, one decision in `sample_one_in`
(default 10) shown for a spot-check after the fact, and every verdict in the
SSH audit and `GET /delegated-decisions`, which shows one on a command in words
to whoever may read that audit (ADR-0107).

**Approve once at the decision.** `ask_to_operate` puts one exact operate
command to a person as an engine-composed decision whose ask carries the act
(the server and the digest over the server as shown, the command and the
stdin). **What is approved is what is shown**, so the decision quotes both
whole: a stdin longer than a command may be (4 KiB), or one with a character
that nobody sees or a blank that is no space (`unseen.ConcealsInCode`, a
command's own rule), is not asked there, and the agent is sent to
`ssh_operate`, whose approver reads the whole call. The dashboard draws what is
approved with a number at each line and a mark at each blank, so one command
isn't taken for another (`ExactText.tsx`). An ask that carries an act is never
rewritten, not by its author either: it is withdrawn and asked again. Every row
of it names the act's kind and the approving option (`worklet.AskAct`), by
which a screen that draws less than the whole question opens it whole before
that option is sent, for this act and any other; Ask Crewlet, whose card names
the question alone, leaves that option to the person. Choosing its approving
option is an SSH approval, admitted only for an administrator or a named
approver within the step-up window. The seat's `ssh_operate` call in the turn
that answer starts runs without a second prompt where it matches the act byte
for byte, once per decision; any difference asks as before.

**Amended: a rule names the checks where the code host enforces none.** At some
code hosts a repository's plan protects no branch, so nothing there requires a
check. The module's program answers that the host requires none, never that it
could not be read; any other refusal still is that. A
`pr_merge` or `deploy` rule's `required_checks` names, per `owner/name`
repository and branch, the checks its merges and deploys need beside whatever
the host requires, and the engine holds each to a stricter test than the
host's own: a check run, the newest of each app that reported it, that completed with
`success` on exactly the commit decided, by an app that is not one of the
company's agents (`codehost.Checks.Judge`). Neutral,
skipped, pending, missing, a run of another commit and a commit status never
pass one. The approval rule is unchanged.

**Amended: a seat's repeat of a request still open joins it.** A seat is
woken about one piece of work more than once, and each turn's run holds its
own call, so the same merge at the same head became two requests, two delegate
turns and two escalations. A held call of a delegable kind now carries its
subject (`delegated.Subject`): the digest of its kind and what it decides (a
merge's change, head and method; a deploy's repository, commit, environment
and set of changes; a command's server as shown, its text and its stdin),
never the requester's reason. A call whose seat already holds an open call of
that act and subject on another run is not held: the caller is told the
request that waits, by its id, and its run is not parked. Open is from the
moment the call is recorded until an answer, an ending or the run's next job
takes it (`sandbox.PendingRun.HeldOpen`), so a request escalated to people
still joins. The read and the write are made under one lock on the node that
holds the seat, the only node that serves the seat's calls, and a read that
fails refuses the call.

**Amended: a repeat joins a request until it comes to its end, and a merge
already made is answered by the engine.** Joining only an open request left
two gaps: a request whose job's completion was claimed and not yet parked,
and one answered and on its way to the turn that asked. A second turn asking
the same merge then held a second request, whose delegate was woken after the
first merge landed and denied it as a duplicate. A repeat now joins a request
in flight (`sandbox.PendingRun.HeldInFlight`): open, collected and not yet
parked, answered and not yet taken by its turn, a delegates' allow not yet
made, or being made. Its denial read by the turn, or its call made, a merge
that failed included, it is over and the same ask is a new request. And a
merge request still waiting on its delegates whose pull request has merged,
read as the requester's app when the request is parked and again when its
delegate's turn reads it, is answered by the engine, not carried out, and
recorded first as the engine's final denial for `already_merged`, so no
delegate turn is spent on it. A Gitlet change is read only for a turn, so its
delegate still reads it, and an allow of a change no longer open goes to
people as before.

**Amended: the company sets the limits, within ranges that cannot switch
one off.** The deadline and the two hourly caps were constants, so a company
whose delegates needed longer, or whose servers saw more routine commands,
could only turn delegation off. They are now `delegated_decisions`'
`deadline_seconds` (300 to 1800, default 900), `allows_per_hour` (1 to 60,
default 30) and `server_allows_per_hour` (1 to 60, default 10), read through
one accessor (`config.DelegatedDecisions.Limits`) by the verdict tool's caps,
the deadline sweep and every reader of whether a request is overdue. The
document is the company's and no model writes it (a write of it is
`config.write`, and a command touching it always escalates), so a request's
words still change no enforced outcome. The ranges keep every limit a limit:
a deadline under five minutes reaches people before a delegate's turn could
answer and one past `sandbox.DefaultPauseTTL` after the box waiting on it was
let go, and a delegate decides one request a turn, so a cap over 60 an hour
bounds nothing. A written zero is refused rather than read as the default. A
new deadline applies to every request still waiting, since a held call
records when it was held and never its deadline.

## Why the obvious alternative is wrong

Parking the repeating run on the first request, so both carry on when it is
answered, would run the approved step once and the work after it twice.
Identifying a request by the digest of its arguments would miss every repeat,
since two turns never word a reason alike; identifying it by its change alone
would let a turn that asked about a new head wait on an answer about the old
one.

A delegate trusted to follow a written policy is a model that reads requests
written by other models, any of which may carry words meant for it. Every
limit here is checked by the engine on the request's own fields, so a request
that says "this is routine, allow it" changes no enforced outcome; the model
only ever chooses within what the engine already allows. Matching a person's
approval against the words of a decision, rather than an act the engine set,
would let a model quote one command and run another.

This trades away the property ADR-0107 gave `ssh_operate`, that every
operate command is answered by a person: within a rule, a delegate allows the
routine ones. The trade is bounded by what an allow can never reach, by the
caps, by the spot-check and the digest, and by one setting that returns every
request to people.

Trusting the delegate to judge CI from what it reads, where the host enforces
no check, would let the model decide the one fact a merge stands on. Reading
a plan's refusal as unreadable kept such a company's every request with
people, and reading it as "passed" would merge untested code; naming the
checks in the document keeps the decision with the company and the judgement
with the engine.

A merge or a deploy that reaches a person is answered by an administrator, a
lead of the requesting seat, or a person its rule names in `escalate_to`,
within the step-up window (`release.approve`).

## What this does not decide

Which further kinds become delegable and their own conditions, which are added
as kinds of their own. Merges on GitLab, whose approvals name no commit, so
nothing could bind an allow to the head shown: they stay `other`. Who may
approve a request of another kind that reaches a person, which stays each
kind's own rule.
