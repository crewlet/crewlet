# ADR-3915: Agents' email runs inside the engine, and no person stands in between

- **Status:** accepted
- **Authority:** `internal/email`
- **Enforced-by:**
  - `internal/email.TestAnAgentsAddressIsItsHandleAtTheCompanysDomain`
  - `internal/email.TestTheNamesNoAgentMayHaveAreHandles`
  - `internal/config.TestThisVersionRefusesToTurnEmailOn`
  - `internal/config.TestEmailOnAsksForEverythingItRunsWith`
  - `internal/config.TestEmailIsRefusedWhereAnAgentRunsOnTheEnginesMachine`
  - `internal/config.TestNoAgentIsCalledWhatAMailDomainMeansOtherwise`
  - `internal/config.TestACheckOfEmailRunsOnWhatAHelperCanRunOn`
  - `internal/config.TestTheSecondCheckSharesNoEntryWithTheFirst`
  - `internal/email/door.TestEveryRuleRefuses`
  - `internal/email/door.TestNoErrorLeadsToAccepted`
  - `internal/email/mailcheck.TestNoErrorIsAYes`
  - `internal/email/mailcheck.TestNoErrorLetsAnEmailLeave`
  - `internal/email/mailout.TestNoSecretWeHoldLeaves`
  - `internal/email/mailout.TestALinkFromNoSourceIsAFault`
  - `internal/email/mailout.TestTheLastBytesWaitForAhead`
  - `internal/config.TestOnlyATestRunsEmail`
  - `internal/engine.TestWhatIsNotReadYetIsANo`
  - `internal/engine.TestTheStopWinsUntilItIsLifted`
  - `internal/engine.TestLiftingAStopTurnsNothingOn`
  - `internal/email/mailserver.TestNobodyElseOpensAnEmail`
  - `internal/email/mailserver.TestNothingBehindTheWallsHoldsAKey`
  - `internal/engine.TestASilentModelIsNeverAYes`
  - `internal/engine.TestTheChecksHaveRunsOfTheirOwn`
  - `internal/agent/builtin.TestAnAnswerGoesOnlyToWhoWrote`
  - `internal/agent/builtin.TestTheBytesThatAreCheckedAreTheBytesThatLeave`
  - `internal/agent/builtin.TestAnAgentReadsOnlyWhatTheCheckLetThrough`
  - `internal/agent/builtin.TestAnOutsidersWorkWritesFirstToNobodyOutside`
  - `internal/agent/builtin.TestAnOrderGoesOnWhileTheAgentWorks`
  - `internal/agent/builtin.TestAFollowUpTakesTheOrderOfItsSchedulingTurnAlong`
  - `internal/agent/builtin.TestAColleagueSeesOnlyEmailTheyMaySee`
  - `internal/engine.TestNoSecretOfTheCompanyLeavesInAnEmail`
  - `internal/email/mailready.TestThePrintedEntriesProveOurOwnEmail`
  - `internal/engine.TestCantTellNeitherOpensNorShuts`
  - `internal/engine.TestABoxThatReachesPort25IsFound`
  - `internal/config.TestEmailIsRefusedWhereAnAgentSharesTheServersNetwork`
  - `internal/engine.TestThePortIsOpenOnlyWhileAllHolds`
  - `internal/engine.TestAnOpenTryShutsTheDoor`
  - `internal/engine.TestSwitchingOffSaysNoYes`
  - `internal/engine.TestNothingLeavesUnchecked`
  - `internal/engine.TestEveryStepSurvivesADeath`
  - `internal/engine.TestTheirWordsReachNoAgent`
  - `internal/email/mailserver.TestNoSecretEntersALockedProcess`
  - `internal/email/mailout.TestARelayWithoutItsCertificateGetsNothing`
  - `internal/email/mailread.TestAReturnedEmailSaysWhy`
  - `internal/engine.TestAGuessedAddressDoesNotExist`
  - `internal/engine.TestASignUpAddressTakesItsSiteAlone`
  - `internal/api/queries.TestAnAdminReadsASystemsAddress`
  - `internal/engine.TestTheDoorAsksEveryTest`
  - `internal/engine.TestAStrangersEmailIsAnswered`
  - `internal/email/door.TestAColleaguesEmailIsTheirsOnlyAsTheySentIt`
  - `internal/engine.TestAColleagueWhoseEmailCanBeACopyIsAnOutsider`
  - `internal/email/door.TestNobodyIsAnsweredForWhatTheyNeverSentHere`
  - `internal/agent/builtin.TestWhatASiteSentIsTheAgentsAlone`
  - `internal/agent/builtin.TestADetourThroughAChatsSessionShowsNoEmail`
  - `internal/api.TestAgentsEmailIsNeverReadThroughTheAssistant`
  - `internal/api.TestEveryReadOfATrailAsksTheRightToItsEmails`
  - `internal/engine.TestAMeetGoesOnOnlyInASessionItsWorkMayHaveAllOf`
- **Tag-status:** unreleased

## The decision

**Agents' email is a part of the engine, and nothing else takes part in it but
the other side's mail server, and a relay where the company names one.** Every
agent has one address, its handle at a domain of the company's. The mail server
is processes of the engine's own binary that can reach nothing and hold no
secret, and only they open what a stranger sent. Whatever an agent reads or
writes in an email passes fixed rules and then a model of the company's choice,
in both directions, before it reaches the agent or leaves. No person stands in
between. The agent that reads is the company's normal one, with every tool it
always has, so while email is on no agent's commands run on the engine's own
machine.

A relay is a mail server of somebody else's that takes the agents' emails, once
they are checked and signed, and hands them on. It is for a host that lets no
server out to others' mail servers, and off unless it is named. The engine's own
process logs in there behind a good certificate, since nothing that speaks with
strangers may hold a password. It keeps that connection, and passes on what the
relay and the process that carries the email say to each other. It opens no email
for that.

An email is one of the company's people's only as they sent it to the agent
themselves, and lately. SPF and a signature prove whose words it holds, and both
hold on a copy that somebody sends on too, so the return address, the receivers
and a signed date have to agree. Otherwise it counts as an outsider's, and the
agent hears why.

For the same reason an outsider gets no word of the engine's own where nothing
shows that they sent the email to the company, only what an agent answers them,
and the agent hears that it may be a copy. The price is that an email which
reached the company through an address it doesn't own can end without any.

A program that the company listed, a system or a site that an agent signs up at,
writes to an address of its own. The engine makes that address with a secret of
the company's, takes there only what is proven to come from that one writer, and
nobody answers. The address is a credential: Crewlet shows it to an administrator
and to its agent alone. What came there names it, for whoever may read that
agent's emails.

An agent writes to somebody who has not written only in work of the company's
own: for one of its people, an agent or a schedule, or by itself. Work for
somebody outside says so through every hand it is passed on to, and writes to
nobody but them. The company's own work that came with an outsider's words says
that too, and begins no email until one of its people writes on it
([ADR-0109](0109-a-turn-somebody-woke-is-held-to-the-apps-they-use.md)). The
check reads who asked for such an email and for what as the engine has it, and
never as the agent says it: what the agent had said to them before, and what it
noted for a turn it planned itself, stand apart from the order as the agent's own
words. What a colleague only quotes or forwards is no order either, since somebody
else wrote it, and the check doesn't get to read it. Of what another app brings only
what whoever acted there wrote is an order, and of an agent only a comment or a
message that it has just written. The text of a ticket that a colleague hands on is
none, since anybody may have changed it by then: it counts as something the agent
read, and so does a title or a reason that an agent wrote at work with an outsider's
words.

What no agent reads or wrote needs no model: a fixed sentence of the engine's
own, such as the one for whoever waited in vain, and an automatic reply or a
notice of failed delivery. Of a notice an agent learns why its email came back, as
one of a few reasons that the engine has words for. Nobody reads what either of
the two says.

Who may see an agent's emails is one decision for each kind of reader, and every
way to what a turn did with one asks it. A turn of the agent asks whom it works for,
for the emails as for its kept sessions, what a harness searches and what it planned
([ADR-0073](0073-a-seats-executor-session-is-a-sealed-object-its-turns-row-names.md)).
A meet asks for the caller's work, before a colleague goes on in a session that is over
([ADR-0169](0169-a-seat-runs-up-to-its-cap-of-runs-one-per-conversation.md)). Each asks
for the turn that would have the emails, whoever's call it is asked in.
A person asks `email.read`, for the emails as for the words of the trail, and the
assistant never has it
([ADR-0052](0052-every-authority-row-says-what-the-assistant-may-do-with-it.md)).

One switch in the company document, `email.enabled`, covers all of it. The right
that every change of the settings needs turns it, and no right of its own does.

A stop stands beside the switch: one record every node watches, which holds email
back at once and wins until an administrator lifts it. Lifting it turns nothing
on. It isn't a setting, since it has to hold where a change of the settings can't
be made or doesn't arrive. A node that hasn't read the switch, the stop or the
company's hold has no email.

What this forbids: a way to an agent for a stranger's words, or out for an
agent's, that skips the rules or the checks, an email to somebody new by the work
of somebody outside, a setting that turns off one of them alone, code of the
engine's own process that opens a message, a check that has a tool or whose
silence counts as a yes, and a read of an agent's past that shows a turn's words and
doesn't ask whether they are an email's.

## Why the obvious alternative is wrong

**A mail service**, which receives and sends for the company through its API,
reads all of its mail, is one more account and key, and takes the agents' email
with it when it is down. A company that runs its own engine could not have email
without it.

**A mail server beside the engine**, such as Postfix with a filter, is a second
program to install, update and watch, with settings of its own that have to be
kept in step with the engine's. It would open strangers' mail in a process that
has a disk and a network, which is what the wall takes away.

**A mailbox at a vendor for each agent** has to be made by hand, and its login
opens more than mail. The vendor has also taken a message before any check of
the company's reads it, so whoever wrote can no longer be refused by their own
mail server and has to be told in a second email, if at all.

**A person who approves** each message makes an agent that answers into a queue
that waits for somebody to be at work, and whoever approves a hundred a day
stops reading them.

**A limited agent** that reads mail and has few tools can't do what the writer
asks for. It would hand the request to a normal one, with the same words in it.

The price of the normal agent is that words that get past the checks reach every
tool it has. The checks make that rare and can't rule it out, and the docs of
the settings must not say otherwise.

## What this does not decide

- The engine's own mail, such as an invitation's link. It goes through the hook
  the operator runs, as ADR-0189 has it.
- Which models check, what they may spend, and how many emails may pass. Those
  are the company's settings.
- An address for a person. People keep the email they have.
