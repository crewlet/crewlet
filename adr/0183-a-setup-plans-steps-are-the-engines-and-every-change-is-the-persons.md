# ADR-0183: A setup plan's steps are the engine's, and every change is the person's

- **Status:** accepted
- **Authority:** `internal/assistant/plan`
- **Enforced-by:**
  - `internal/assistant/plan.TestAPlanIsTheIntegrationsOwnSetupInOrder`
  - `internal/assistant/plan.TestAStepMovesOnlyWithTheSetupOrThePerson`
  - `internal/assistant/plan.TestACredentialIsAHandOffAndCarriesNoValue`
  - `internal/assistant.TestAPlanMovesOnlyWithTheSetupOrThePersonAndStaysWithTheConversation`
  - `internal/api/setupapi.TestTheSettingsRouteWritesASettingAndNeverACredential`
  - `internal/api/setupapi.TestARequirementIsCheckedInWordsAndBudgeted`
  - `internal/assistant/catalog.TestEveryWriteIsPreviewedFromTheObjectAsItIsNow`
  - `internal/assistant/plan.TestTheLiveSetupOutranksAStoredCheck`
  - `internal/api/setupapi.TestASettingPreparedAtOneRevisionIsNotSavedOverALaterOne`
  - `internal/assistant/catalog.TestASetupSettingIsNeverAGenericChange`
- **Tag-status:** unreleased

## The decision

Ask Crewlet takes a person through an engine setup (an integration's
connection, for now) as a **setup plan**: a card the engine builds and redraws,
never steps a model writes. It amends ADR-0051 for setups.

- **The steps are the engine's.** A plan is built from the setup surface's own
  answer, read as the person: the integration's guide steps in order, each form
  field a step names as a step of its own, and every other field a person
  answers after them. Each step's title, where it is taken, the value a form
  step proposes, the values to copy and the vendor page come from that answer
  and the integration's vendor pages (ADR-0061's amendment). The model may only
  start a plan for an integration and name a step by its id; it reads each
  step's id, title, place and state, and no value to copy. Text in a task, a
  page or a message never adds, drops or renames a step.
- **Every change is the person's approval.** A form step is a setting the engine
  knows the value of (a switch turned on, a region's default); it is one
  proposal (ADR-0051), sent as the person through the settings route
  (`setup.settings.write`), which takes no credential, mints nothing and writes
  as the form's own save does. One approval per step, never a batch.
- **A secret is a hand-off.** A credential, or a value only the person knows, is
  never proposed: the drawer opens the page and points at the field, the person
  saves it with the form's own button, and the plan learns only whether it is
  saved from the setup's state. The value never reaches the model, the wire, a
  log or a card. `setup.connect` stays on the human-only list (ADR-0052).
- **A step moves only with the setup or the person.** Done is read from the
  setup (a value held, an integration connected first, the company's identity
  seen at the vendor by a check) or is a step with nothing to check the person
  said they did. The person's own moves (stopped, optional steps skipped, each
  step's last check) are kept with the conversation; a check is that one
  requirement's check, made as the person and budgeted, answered in words.

## Why the obvious alternatives are wrong

**Letting the model write the steps, or the card.** A plan the model writes is
the model's claim about a setup, and a task's text could add a step that asks
for a password; the person would follow it because it looks like the
product's.

**Letting the assistant take `setup.connect`.** Its body carries vendor
credentials and its pass mints them; a proposal would store the credential
and hand it to a model's context. A setting with no credential is its own verb
instead, as an agent's access is (`setup.access.write`).

**Keeping the steps with the conversation.** They would go stale the moment
the setup moved elsewhere; only the person's own moves are theirs to keep.

## What this does not decide

How the drawer lays a plan out (`dashboard/src/app/assistant`), and the setup
surface's own checks of a credential before it is stored (`internal/setup`).

## Amendment: every goal may draw a plan, and a setup is one step source

Which goals other than an integration's setup draw plans is decided: every
goal may, composed by the model from typed steps the engine binds
([ADR-0184](0184-ask-crewlet-guides-a-goal-as-a-plan-of-typed-steps.md)). An
integration's setup stays engine-built and is never revised by a model; a goal
plan names it as one setup step. A setup's form step is a change step whose
tool is `do_setup_step`.
