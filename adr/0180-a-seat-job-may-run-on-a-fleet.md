# ADR-0180: A seat job or helper may run on a fleet, written `fleet:<key>`, and every company has default-fleet

- **Status:** accepted
- **Authority:** `docs/concepts/llm-fleets.md`
- **Enforced-by:**
  - `internal/config.TestAFleetReferenceIsAcceptedWhereOneKeyIsAndRefusedInAList`
  - `internal/config.TestEveryFleetRuleRefusesWhereWrittenInItsWords`
  - `internal/config.TestDefaultFleetIsSynthesisedAndNeverServedUnwritten`
  - `internal/config.TestAPinnedSeatIsUnchangedByFleets`
  - `internal/api/configapi.TestDefaultFleetCannotBeDeletedOrRenamed`
  - `internal/api/configapi.TestDefaultFleetIsWrittenOnlyOnceChanged`
  - `internal/config.TestAFleetWithNoModelIsNoCheckOfEmail`
- **Tag-status:** unreleased

## The decision

**A fleet is a named set of `providers.llm` entries of one model class on one harness** (`providers.llm_fleets`; the class is gone, by the amendment below), and `fleet:<key>` is accepted wherever one entry key is: a seat's `llm` in its single form, each `llm` mapping value, each `llm_<phase>`, `assistant.model` and `advisor.model`. It is refused inside a list, since a fleet replaces the hand-ordered fallback list. A field naming an entry key or a list is pinned and resolves exactly as before. `config` holds the shape and the references; resolution, the pick and the readings belong to the runtime, which asks `config.Company.FleetMembers`.

**default-fleet always exists.** Every read and validation sees it, synthesised as an empty balanced fleet until a write changes it; `GET /config` never serves it while synthesised, so an operator's rendered document and the engine's never drift on it. It is never deleted and never renamed. An empty fleet is valid and a seat job or helper may be set to one: it waits, warned of and never refused.

## Why the obvious alternatives are wrong

**A fleet as a longer list in `llm`** keeps the order fixed by the author, so the first entry is spent first on every seat, which is the imbalance fleets exist to remove; and a list cannot say which entries are interchangeable.

**Members of mixed classes** would let the pick move a seat's work to a weaker model without anyone choosing it.

**Writing default-fleet into every document** would change every stored revision on upgrade and make a rendered document differ from the one read back.

## What this does not decide

How a balanced fleet picks a member, how its readings age, and what a pick records: the runtime's package doc holds those.

## Amendment: a fleet keeps one harness, and its author chooses its models

The class was read off the model id: `opus`, `sonnet`, `haiku` or `codex` anywhere in it, else the id itself. So the engine took Opus 4.1 and Opus 5.5 for one class, refused a fleet of two models nobody would call unequal, and needed a release for each new family. It has no way to know which models are alike, and must not guess ([ADR-2950](2950-a-harness-owns-its-models-context-window.md) says the same of a model's window).

**A fleet's members share a harness and nothing else.** That much is needed: a session is continued only by the harness that wrote it, so any member can take up any seat's work. Which models they run is the choice of whoever lists them, who sees each one's model where it is picked.

**Nobody's work changes model unasked** still holds, wherever the dashboard would do the choosing: a model added to the company joins the default fleet by itself only where that fleet is empty or runs that very model, and deleting a fleet offers first what runs its own models.

## Amendment: email is not on while a check of it has no model

A seat job or helper on an empty fleet waits, and is warned of. The two checks of agents' email are helpers too ([ADR-9999](9999-agents-email-runs-inside-the-engine-and-no-person-stands-in-between.md)), and an email goes no further without their answer, so with one of them on an empty fleet nothing would come in or go out. **A document that turns email on so, or takes the last member out of such a fleet while email is on, is refused.** While email is off, a check waits like any other helper.
