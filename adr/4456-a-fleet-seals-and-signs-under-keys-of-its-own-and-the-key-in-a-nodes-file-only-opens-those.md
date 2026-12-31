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
  - `internal/config.TestTheKeysInAFileAreReadAtNamedPlacesAlone`
  - `internal/engine.TestANodeGoesByItsFleetsKeysWhicheverPlaceIsLeft`
  - `internal/engine.TestAFleetThatKeptItsLogsAndLostItsKeysIsMadeNone`
  - `internal/engine.TestAFleetWithSomethingUnderItsKeysIsNoNewOne`
  - `internal/engine.TestARunningEngineSealsUnderTheKeyThatCameIntoUse`
  - `internal/engine.TestANodeDownThatCannotOpenTheKeysTakesNoOrders`
  - `internal/engine.TestWhatStandsInForAnEngineGoesByTheFleetsKeys`
  - `internal/engine.TestAnyKeyOfTheBackupsNodeIsEnough`
  - `cmd/crewlet.TestAnImportMakesTheFirstKeyAndLaterCommandsGoByIt`
  - `cmd/crewlet.TestAnotherKeyInTheFileMovesNoSecret`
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

When the fleet's keys are renewed, and how an old one is refused once somebody else may have it. Where the key in a file comes from,
which is `internal/config`'s.
