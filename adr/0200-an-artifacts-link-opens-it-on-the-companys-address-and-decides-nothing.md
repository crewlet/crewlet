# ADR-0200: An artifact's link opens it on the company's address and decides nothing

- **Status:** accepted
- **Authority:** `internal/artifacts`
- **Enforced-by:**
  - `internal/artifacts.TestAnArtifactsLinkIsItsLabelUnderTheLinkPrefix`
  - `internal/api/auth.TestAnArtifactsLinkIsUnguardedAndTheArtifactsAPIIsNot`
  - `internal/api.TestAnArtifactsLinkOpensItsStandalonePage`
  - `internal/api.TestAnArtifactsLinkAnswersEveryCallerAlike`
  - `internal/api.TestALinkThatNamesNoArtifactIsNotFound`
  - `internal/api/artifactsapi.TestACallerWithNoRelationIsToldTheArtifactIsNotFound`
  - `internal/engine.TestAnArtifactsLinkIsOnTheCompanysAddress`
  - `internal/agent/builtin.TestAnArtifactIsNamedByEverySpellingTheEnginePrints`
  - `internal/api/queries.TestALinkIsPreviewedAsTheRecordItOpens`
  - `internal/api/queries.TestAnArtifactIsAnsweredWithItsLink`
  - `internal/api/artifactsapi.TestTheDashboardReadsAnArtifactsLinkAsTheEngineSpellsIt`
- **Tag-status:** unreleased

## The decision

**An artifact's link is `<api.external_url>/artifact/<label>`**: the company's
own address, the singular `/artifact/` (the plural `/artifacts/{id}` is the
API's JSON for the same id), and the artifact's 26-character label, the
spelling its frame host already uses. `artifacts.ID.Link` builds it and
`artifacts.LinkedAt` reads it back, and nothing else spells it: the engine's
artifact tools hand it out as their `url`, a decision citing it cites the
artifact (ADR-0160), a chat message carrying it is previewed as the artifact,
and a tool reads it as the artifact it names. The route also takes the id.

**It is the link the dashboard copies.** Every artifact the API answers
carries it as `link`, and the dashboard's Copy link copies that, never an
address of its own. A link pasted into a message is drawn as the artifact by
the dashboard's contract spelling of the prefix and the label, held to the
engine's.

**The route decides nothing.** `GET /artifact/{ref}` on `api.port` answers
`302` to the artifact's standalone page in the dashboard under
`api.external_url`, and a reference that names no artifact `404 not_found`.
It is exempt from the guard as the dashboard's shell is, reads no session,
token or row, and answers every caller alike. The page it opens is where the
decisions are: a browser with no session signs in first and returns to it, and
the page's reads ask the authority table as the person signed in, answering an
artifact nothing holds and one the reader has no relation to alike, before
the frame is minted on the artifacts origin (ADR-0035).

## Why the obvious alternative is wrong

**Deciding access at the link.** A signed-out browser cannot be decided, so the
route would still have to send it to the dashboard; a signed-in one would be
decided twice, once here and once by the page's reads, by two callers of the
same table that can drift. A refusal written here is the JSON envelope a person
reads in a bare tab, where the page draws the artifact's own refusal with the
way back. And an exempt route that acted on the session it found would be
the one place a session the guard refuses (an enrolment-only one, or one whose
seat is gone) is still decided on.

**The dashboard's own address as the link** (`/dashboard#/artifacts/<id>`),
for its Copy link or anywhere else. A fragment never reaches the server, so
no route can answer for the address, and it ties every link ever shared to how
the dashboard routes its screens.

## What this does not decide

Who may open an artifact (ADR-0034, `internal/authz`), or how its frame is
minted and served (ADR-0035). A folder has no link: its Copy link copies its
page's address. The address a browser lands on after an issuer's sign-in is
`internal/api/authapi`'s.
