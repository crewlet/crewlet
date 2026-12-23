# ADR-3320: People are told on their own devices of what waits on them, which is read and never sent off

- **Status:** accepted
- **Authority:** `internal/pushduty`
- **Enforced-by:**
  - `internal/pushduty.TestAThingIsToldOnceAndAgainWhenItSaysMore`
  - `internal/pushduty.TestWhatTheySawIsNotTold`
  - `internal/pushduty.TestTheNextHolderTellsWhatIsNewSince`
  - `internal/pushduty.TestOneNodeTellsPeopleAtATime`
  - `internal/engine.TestTheLeaseOnTellingPeopleIsAFitNodes`
  - `internal/api.TestWhatWaitsOnAPersonReachesTheirBrowser`
  - `internal/api/queries.TestWhatWaitsIsReadAsThePersonItWaitsOn`
  - `internal/personpush.TestEveryReasonIsToldOrSaidNotToBe`
  - `internal/pushdevice.TestAMessageIsJudgedOnTheDeviceAsItStands`
  - `internal/pushdevice.TestADeviceEndsWithItsSessionAndNotWithItsDeadline`
  - `internal/webpush.TestANotificationIsTheStandardsMessage`
- **Tag-status:** unreleased

## The decision

Somebody who works only in the engine's own chat and tracker hears of a question or a
mention on their laptop or phone, from the engine itself.

- **What is told is read, never sent off.** Whatever writes a comment, a question or an
  alarm knows of no phone. One duty of the fleet looks at what waits on each person who has a
  device, through the reads their Inbox and chat are drawn from and as that person, and
  tells what is new. So nobody is told of a thing their own screen would refuse them.
- **The fleet keeps what was told, and never what waits.** The coordination store holds a
  digest of each thing told, so the next node to hold the duty repeats nothing. What waits
  is read from its own rows at every look.
- **A device is a browser, spoken to in the browsers' own standard** (Web Push): the engine
  seals each message for that browser and hands it to the push service the browser named. No
  service of the project's stands between, and one added later, for an app, takes the
  same messages.
- **A device outlives the sign-in it was added from, and nothing that ends one sooner.** A
  sign-in runs out in days, sooner than a phone is opened again. A sign-out, a changed
  password, a suspension or a removal ends the device, judged as each message goes.

## Why the obvious alternative is wrong

The obvious shape sends a message off as each thing happens: a publish beside the write, a
queue, a consumer. Nine parts of the engine hold something that waits on a person, and each
would have to remember to publish, for good. What is queued is told though its person has
answered since, on the laptop beside the phone that then rings. What a node wrote and did
not get to publish is told to nobody; what is read is told a moment later. And who is using
a dashboard, who asked not to be disturbed and who may still read the thing are questions
about now, which a queue answers with then.

The other shape goes through Slack or email, both of which reach a phone already. A company
that keeps its conversation in the engine would run a second product to hear about it.

## What this does not decide

An app of the project's own, and the push service one needs. What wakes an agent: its
mailbox does, and a person has none. What a vendor tells a person of its own surface. What
the engine mails an administrator (`platform_mail`, ADR-0189).
