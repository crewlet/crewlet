# ADR-4456: A fleet seals and signs under keys of its own, and the key in a node's file only opens those

- **Status:** accepted
- **Authority:** `internal/fleetkeys`
- **Enforced-by:**
  - `internal/fleetkeys.TestWhateverANodeSealsOpensAtEveryOther`
  - `internal/fleetkeys.TestANewFleetsFirstNodeMakesItsFirstKey`
  - `internal/fleetkeys.TestAFleetThatLostItsKeysGetsNoOther`
  - `internal/fleetkeys.TestNodesThatEachBringAKeyGoByTheOneThatTheStoreTook`
  - `internal/fleetkeys.TestANodeThatCantOpenTheFleetsKeysDoesNotStart`
  - `internal/fleetkeys.TestTheKeyInTheFilesChangesWithoutTheFleets`
  - `internal/fleetkeys.TestWhatTheStoreLostIsPutBack`
  - `internal/fleetkeys.TestARunningNodeGoesByAKeyOnlyOnceItKeepsIt`
  - `internal/fleetkeys.TestACommandGoesByWhatItsNodeKeeps`
  - `internal/coord/kv.TestFleetContract`
  - `internal/fleetkeys.TestARenewedKeyComesIntoUseOnceEveryNodeHasIt`
  - `internal/fleetkeys.TestWhoeverRunsAsTheNextKeyIsMadeIsWaitedFor`
  - `internal/fleetkeys.TestAKeyComesIntoUseInTheStoreAloneWhoseNodesWereAsked`
  - `internal/fleetkeys.TestANextKeyThatANodeCantOpenHoldsTheRenewalUp`
  - `internal/fleetkeys.TestANextKeyThatNobodyCanOpenGivesWay`
  - `internal/config.TestTheKeysInAFileAreReadAtNamedPlacesAlone`
  - `internal/engine.TestANodeGoesByItsFleetsKeysWhicheverPlaceIsLeft`
  - `internal/engine.TestAFleetThatKeptItsLogsAndLostItsKeysIsMadeNone`
  - `internal/engine.TestAFleetWithSomethingUnderItsKeysIsNoNewOne`
  - `internal/engine.TestARunningEngineSealsUnderTheKeyThatCameIntoUse`
  - `internal/engine.TestANodeDownThatCannotOpenTheKeysTakesNoOrders`
  - `internal/engine.TestWhatStandsInForAnEngineGoesByTheFleetsKeys`
  - `internal/engine.TestAnyKeyOfTheBackupsNodeIsEnough`
  - `internal/engine.TestTheFleetsKeysAreRenewedByThemselves`
  - `internal/engine.TestAnEngineRenewsTheKeysAndMovesAllThatIsSealed`
  - `internal/backup.TestTheObjectsAreSnapshottedAfterEveryLogAndTheKeysLast`
  - `internal/engine.TestAKeyThatSomebodyAsksForIsInUseByTheAnswer`
  - `internal/engine.TestWhoAsksForAKeyIsToldWhomItWaitsFor`
  - `cmd/crewlet.TestAnImportMakesTheFirstKeyAndLaterCommandsGoByIt`
  - `cmd/crewlet.TestAnotherKeyInTheFileMovesNoSecret`
  - `internal/fleetkeys.TestNothingCountsThatAnOlderKeySignedForAPersonOnceEverybodyIsSignedOut`
  - `internal/fleetkeys.TestNoKeyThatWasThereBeforeDoesForASignOut`
  - `internal/fleetkeys.TestWhatWasAnywhereBeforeStaysEnded`
  - `internal/fleetkeys.TestANodeThatCantOpenTheKeyInUseLetsNobodyInByOneThatWasEnded`
  - `internal/api/iamapi.TestEverybodyIsSignedOutByAnotherKeyFirst`
  - `internal/iam/session.TestABearerWhoseKeyCountsNoMoreIsRefused`
  - `internal/api/authapi.TestADeviceIsFiledUnderTheCompanysNumber`
  - `internal/engine.TestNoNodeTakesAnOlderKeyOnceEverybodyIsSignedOut`
  - `internal/engine.TestNothingSignedForAPersonOutlastsSigningEverybodyOut`
  - `internal/iam/session.TestACookieIsRenewedUnderTheKeysThatLetItIn`
  - `internal/engine.TestASignInEndsWithTheSessionItWasStartedIn`
  - `internal/api/trips.TestATripEndsWithTheSessionItWasBegunIn`
  - `internal/engine.TestAnAdministratorSignedOutMeanwhileChangesNobody`
  - `internal/engine.TestNobodyChangesAnybodyOnRowsThatLackTheirEnd`
  - `internal/statelog.TestAWriteDecidedOnTheWholeLogWaitsForAllOfIt`
  - `internal/pushdevice.TestADeviceEndsWithItsSessionAndNotWithItsDeadline`
  - `internal/engine.TestWhoeverIsInIsDecidedAgainOnceTheKeysChange`
  - `internal/api.TestAnAnswerStillComingInEndsWithItsSession`
  - `internal/api/auth.TestARequestWhoseBodyComesInLateIsDecidedAgain`
  - `internal/gitlet/host.TestAPushLandsOnlyWhileItsPusherIsLetIn`
- **Cost-when-tried:** the keys in the files sealed and signed everything. To renew one, a person wrote the new key into every node's file, started each node again, made it the active one in every file, started each again, ran two commands, and then waited a week and more, going by a list, until nothing under the old key could be left. Whoever took it out too early lost what still was.
- **Measured:** 400 simulated fleets, whose nodes started 25,781 times and were killed 14,495 times while their stores were lost or came back older 5,530 times, their disks were lost 4,574 times and the keys in their files changed 2,602 times. Whatever any node sealed (20,470 times) opened at every other, and no two keys were in use at once. The same held in 24,000 more of them, run once. An earlier rule failed in one of the 400 (below).
- **Tag-status:** unreleased

## The decision

There are two levels of key, as CockroachDB ([its store and data keys](https://docs.cockroachlabs.com/docs/stable/encryption)),
Vault ([its root key and keyring](https://developer.hashicorp.com/vault/docs/internals/rotation)) and Nomad
([its wrapped keyring](https://developer.hashicorp.com/nomad/docs/manage/key-management)) have them.

**The key in a node's file is the operator's.** It lets the node in at the broker
([ADR-0094](0094-the-fleets-broker-admits-only-a-key-derived-from-secrets-keys.md)) and opens the fleet's own keys. Nothing else is sealed or signed under
it. A gate names the few places that read it.

**The fleet's own keys are the engine's.** The first node of a new fleet makes one. Each is a record in the coordination store,
sealed under the keys of the files, and each node keeps a copy in its own database. They seal and sign everything else: the stored
credentials and revisions, people's names and addresses, each record on a log, sign-ins, the token of each run. So a new key reaches
every node without a file, a restart or a person.

**No key is let go by itself.** A dozen kinds of things are sealed or signed, some of them for as long as the company lasts.

**What has to stay the same is derived from the first of them**, such as the id that a sign-in's pause goes by. Everything else is
derived from the one in use, or from each of them where all are read.

**A node that can't open one of them needs another key in its file.** It doesn't start, and one that runs goes on with those that it
has. Whatever it can't open then says so in the same sentence everywhere (`keyring.Shut`), which leads to the one warning that
names the key its file needs.

**No key is made for a fleet that has something under one.** A node that finds no key, but a company, a secret or a log, doesn't
start: under a new key nothing of it would open. A node that ran before brings the old ones back from its own copy.

## Why the obvious alternatives are wrong

**The keys in the files alone, with a command that sees to every file.** The files are the operator's. In a cluster they are a Secret
or come out of Vault, where the engine may write nothing, and it would still take two restarts of everything.

**Deriving the fleet's keys from the one in the file.** Nothing is stored, and nothing can be renewed without the file.

**One record for all of the keys**, changed by compare-and-set. A node that read it before the store was lost, and writes after, puts
back what it knew over every key that came since. And a record has a size, so there would be a last renewal.

**A record of which key is in use, by its name.** It can come back to a store that lacks the key itself. No node starts there.

**Marking the key's own record as in use, and going by the oldest of those marked.** This was built first. What is oldest was read
off the number that the store gives each write, and a store that takes a lost one's place counts from the start again. In one of the
400 simulated fleets a key of the lost store and one of the new had the same number, and two nodes sealed under different keys. Now
the store itself decides: under each number of use it takes one record, once.

**A stricter rule for when a key may be made**: that a node's own key counts only once it was in use. A node may be killed between
writing that its key is in use and keeping that by itself. If the store and every other disk were lost after that, the rule would
shut out a fleet whose key is there. So this gap stays: a node that was given a company by a command before its first start has a key
of its own, and where a fleet lost all of its keys and kept its logs, that node starts with it, and doesn't open what is there.

## What this does not decide

Where the key in a file comes from, which is `internal/config`'s.

## Amendment: the keys renew themselves

**Every ninety days the key in use gives way to the next, without anybody asking.** At most 2^32 values may be sealed under one, since
each is given a nonce that is drawn
([NIST SP 800-38D, section 8.3](https://nvlpubs.nist.gov/nistpubs/Legacy/SP/nistspecialpublication800-38d.pdf)). In ninety days that
is more than 550 a second throughout.

**A key is made first and used later.** The next one is in the store, in no use, until every node that runs has said in its status record
that it has it. Only then does it come into use, under the next number, so no node meets anything that it can't open. Any node may take
either step at any time, and two at once do no harm, since the store takes one record under a number. The `fleet-keys` duty sees to it
that somebody does, and then moves what can be moved to the new key.

**Who runs is asked after the keys are read, never before.** A node that starts in between has read the next key by then or is waited for.

**Each use names the store that it was written in.** The first use in a store draws the name, and every later one carries it. A write that
was held up while the store was lost, and landed in the one that took its place, would bring a key into use there that nobody was asked
about. Without the name that happened in 2 of about 4,700 simulated fleets, and with it in none of 20,000, through 136,176 renewals.
Such a use counts for nothing, and its key stays, in no use.

**A node that can't open the next key holds it up for as long as it runs.** To go on without it would shut it out of everything from then
on, for the sake of a date. The `fleet_key_waits` alarm names it, and what its file lacks. **A next key that nobody who runs can open**, as
where the keys of the files that it was sealed under are gone, gives way to another once it is as old as a key in use may be.

**A backup takes the keys after all that is sealed under them**, or it could have a record without its key.

## Amendment: somebody asks for another key

**`POST /secrets/rekey` renews the key at once, by the same rule.** The node that is asked takes both steps, as any node may, and waits up to five
seconds for the others. In a healthy fleet the answer therefore says that the new key is in use, and nobody has to ask again. It is also what renews
the keys of a fleet in which no node has the role of the duty.

**It can't be hurried past a node that lacks the key**, for the reason that holds the duty up. The answer names that node, and what its file needs.

**Asking twice makes no two keys.** Within a minute of the last renewal, or while one waits, a request is the same renewal. A next key that nobody who
runs can open is the exception: past that minute the request makes another one in its place.

**The request moves nothing itself.** What an older key sealed moves by the duty, as after any renewal: an old key goes on opening it meanwhile, so
nothing waits for that.

## Amendment: signing everybody out ends what an older key signed for a person

**`POST /iam/invalidate-all` brings another key into use first, and from then on none that was anywhere before lets a person in.** No key is let go,
so whoever got hold of one, from a stolen disk and the key in its file, could otherwise sign a session for anybody for as long as the company lasts.
Sessions, tickets to artifacts, sign-ins under way and requests on somebody's behalf are therefore judged by the keys that came after. Everything else
is still opened and checked under every key: a record on a log needs the file's key to get to the broker, and a box's token counts only while its run
goes on. What outlasts a session, such as a browser that notifications go to, ends with the key that its session's cookie was signed under too. It is kept
under the company's own number and never under the one that a cookie states, so the end that follows the new key reaches it.

**What somebody began before the end doesn't come about after it.** What is begun in a session and finished outside of it, such as a sign-in at a
vendor, keeps that session's name, and nothing of it is kept unless the session still stands. A change to people is judged again in the snapshot that
it is written on, which holds all that the log did as it was asked for: the broker arbitrates on the person who is changed, and never on whoever changes
them. A barrier says how far the log goes, since a former leader's word on that may be old. A request whose body comes in late is judged again as the last of it arrives, a push as it lands, and an open connection as its node's keys change.

**What a client brings back is worth what the store knows of it**, where a key that has got out could have sealed it. The state of a trip to an app is the
one such text, and is known by a digest of all that it says. An id alone would let whoever has the key put another session beside it.

**Which key came after which is written on the keys.** One that is made to sign everybody out names that operation, and every later one names the last
such key that its maker had read. A key counts if it is the one in effect, or was made by somebody who had read that one, or one that came after it. No
key that existed as everybody was signed out can have, wherever it was. Both names are part of what a key's seal covers, so nobody can change them.
Which sign-out is in effect is read off the key in use, and off nothing else.

**It is over once every node that runs has said that it goes by that use**, or by a later one of the same store. The same operation sent again signs
nobody out who has signed in since, however much later it comes.

**The keys' ranks don't tell which came after which.** Going by them was built first. A rank says so only within the life of one store: after a store
was lost, a key of the old one can have the higher rank of two. In 6 of some 13,500 simulated fleets one from before the sign-out counted again. By the
rule above none did in 40,000, in which everybody was signed out 56,214 times and a backup was restored 33,317 times. In 20,000 of those, run once
more, no session that had been renewed from key to key counted either.

**Nor does a clock**, since the date on a key is one node's word, **nor a list of the keys that ended**, since the one that is out may never have
reached the store.

**One case stays open.** Where the store took the place of a lost one, a node that had been away since before the sign-out can be the first to bring a
key into use there. What had ended counts again, until a key that came after is back in use or everybody is signed out once more. A machine token
that somebody made meanwhile ends only with the latter.
