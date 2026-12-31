# ADR-0179: A seat may hold its own identity at a growth vendor; the company's is the fallback, never a silent one

- **Status:** accepted
- **Authority:** `internal/seataccess`
- **Enforced-by:**
  - `internal/seataccess.TestTheTabSaysWhoseAccountTheAppSees`
  - `internal/engine.TestAnAgentWaitsForItsAccountWhereItMayHaveTheCompanys`
  - `internal/module/connection.TestAnAgentMovesBetweenItsOwnAccountAndTheCompanys`
- **Cost-when-tried:** not tried. Every growth vendor that offers a seat its own identity would record one actor, the company, for every agent's change, and revoking one agent at the vendor would mean revoking every agent.
- **Tag-status:** unreleased

## The decision

At a module that lets a company choose, an agent works with an account of its own or with the company's. The module says which it offers and which an agent has that nobody chose for; the engine holds the choice, and the module's program makes and gives up the account.

**One setting, for every such module.** An agent's part in a connection takes `identity: own | company` (the module's default where unset; writing it is an administrator's, as a level is), and the seat ledger keeps the account the module made. `seataccess.IdentityOf` is the one reading of whose account the app sees, worded there once for the Agents tab and Ask Crewlet.

**Never the company's in its place.** A call of an agent on its own account is refused until that account is ready: otherwise revoking one agent at the vendor would quietly hand it the company's.

**A switch keeps what it leaves.** An agent moved to the company's account has its own turned off and kept, so moving back is no new account.

**Enforcement stays Crewlet's.** What the app lets an account do is a ceiling: every call is still held to the agent's level, scope and the company's spend caps (ADR-0170), and an approved call is made as the agent it was asked for (ADR-0171).

## Why the obvious alternatives are wrong

**Falling back to the company's identity when a seat's own is refused** would turn a revoked agent into one acting as the company, the opposite of what the revoke asked for.

**A setting and wording per module** would have the Agents tab and Ask Crewlet describe an agent's account differently at each app.

## What this does not decide

Which modules offer an agent an account of its own, and how each makes one: a module's definition says so.
