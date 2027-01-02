# ADR-4754: A server joins with a code that lets one machine ask, and a person lets that machine in

- **Status:** accepted
- **Authority:** `internal/nodejoin`
- **Enforced-by:**
  - `internal/nodejoin.TestASignatureIsOfOneSideAndOneMessage`
  - `internal/nodejoin.TestEveryNodeOfACompanyMakesTheSameCode`
  - `internal/nodejoin.TestWhatAMachineIsGivenOpensForItAlone`
  - `internal/engine.TestAServerJoinsOnceSomebodyLetsItIn`
  - `internal/engine.TestACodeIsOneMachines`
  - `internal/engine.TestWhoeverHasNoCodeIsTurnedAwayUnread`
  - `internal/engine.TestACodeOutlivesTheKeyInUse`
  - `internal/engine.TestAServerIsLetInUnderAnIdOfItsOwn`
  - `internal/engine.TestOneOfTwoServersIsLetInUnderOneId`
  - `internal/engine.TestSomebodyEndsAJoinWhereverItStands`
  - `internal/engine.TestNoSettingsAreGivenThatNoRecordSaysOf`
  - `internal/engine.TestTheFileOfAServerThatJoinsHoldsWhatItNeedsAndNoMore`
  - `internal/engine.TestWhatEveryNodeIsToHaveAlikeIsHandedOver`
  - `internal/engine.TestNoFileIsMadeThatAServerCannotStartWith`
  - `internal/config.TestEverySettingOfANodeIsReadBackAsItWasWritten`
  - `internal/api.TestWhoJoinsIsDecidedAsItWasAsked`
  - `internal/api.TestAMachineThatJoinsKnowsWhoAnswersIt`
  - `internal/api.TestWhatAMachineThatJoinsCallsItselfIsAnOutsidersWord`
  - `cmd/crewlet.TestOnlyTheCompanyIsBelieved`
  - `cmd/crewlet.TestAServerJoinsWithOneLine`
- **Tag-status:** unreleased

## The decision

A new server took a settings file that somebody wrote by hand, with the company's keys copied
into it. So the keys went through a clipboard, a chat or a shell's history, and whoever wrote
the file had to know which of the other servers' settings the new one has to share.

Now the dashboard makes a code, and `crewlet join <address> <code>` on the new machine asks to
join with it. A person sees which machine asks and lets it in, and it gets its settings file.

- **A code lets one machine ask, and no more.** It gives nothing by itself. It is used up by
  the first machine that asks with it, and over after an hour if none does.
- **A person lets the machine in, never an agent.** A machine that joins gets the company's
  keys, and nothing takes them back. So letting one in is `fleet.trust`, which only people
  have, and Ask Crewlet can't do it.
- **Neither side trusts the line between them.** The secret half of the code signs each request
  and each answer and never crosses. The settings are sealed to a key that the machine made
  for itself. So it takes no certificate: the dashboard may be opened over plain http, or
  through a proxy that ends the TLS.
- **No copy of the code or of the settings is kept.** Every node works the code out from its
  id, under a key that they all have. The node that answers makes the settings from its own
  file at that moment, so they hold what the fleet runs with now.
- **The machine only ever dials out**, as the server will from then on (ADR-4623), and the
  command runs as an ordinary user.
- **Each hand-over is on record before it happens.** Where the record can't be written the
  machine gets nothing, and asks again.
- **What a machine calls itself is an outsider's word.** Anybody who has the line chose it. So
  an agent reads it fenced (ADR-0040), and a person is told the key's characters, which the
  machine's own screen shows too.

A new server runs agents and keeps none of the company's data. So one that was let in by
mistake can be removed at once, and the keys changed.

## Why the obvious alternatives are wrong

- **Let the code alone admit the machine**, as an auth key of a mesh network or the token of a
  small Kubernetes cluster does. Then the line is worth as much as the company's keys, and it
  passes through shell histories, chats and a cloud provider's start-up scripts.
- **Ask for a yes and no code.** Anybody who reaches the dashboard could ask, under any name,
  as often as they like, and somebody would one day let the wrong one in.
- **Rely on the address's certificate.** Many companies open the dashboard over http on their
  own network, and there whoever stands in between would read the keys.
- **Keep the code's hash, as of a password.** What signs has to be known whole to check the
  signature, so the record would hold what lets a machine ask.
- **Log in to the new machine over SSH and set it up from there.** It needs an open port, an
  account and mostly root, and the server that holds such a login opens every other.
- **Seal the settings when the person says yes, and keep them for the machine.** A copy of the
  company's keys would wait for a machine that may never come for it.
