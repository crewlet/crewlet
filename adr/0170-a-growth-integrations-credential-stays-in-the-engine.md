# ADR-0170: A growth integration's credential stays in the engine

- **Status:** accepted
- **Authority:** `internal/growth`
- **Enforced-by:**
  - `internal/config.TestACredentialOfWhatAnAdministratorAllowsIsNamedUnderIntegrationsAlone`
  - `internal/config.TestAVendorsOwnServerIsKnownHoweverItIsRun`
  - `internal/config.TestAVendorsOwnServerIsRefusedBesideAModule`
  - `internal/agent/builtin.TestAModulesCallIsHeldForAnAdministrator`
- **Tag-status:** unreleased

## The decision

**No credential of a marketing and growth integration (ad, analytics, app
store and publisher products) reaches an agent's box, a tool server or any
field but its own.** Each such integration is a module's, and one is known by
its having a tool that asks an administrator (`asks`). Agents reach the vendor
through the module's tools, which the engine calls: it holds every call to the
seat's level and scope, to the act its tool names and, for spend, to the
company's caps. The company document refuses the variable that a secret setting
of the connection names at any position outside `integrations`, found by walking
the whole document. A module names its vendor's own MCP server in its file
(`replaces`), which is refused while the module is connected. This departs from
ADR-0102 for these integrations alone.

## Why the obvious alternative is wrong

Handing an agent the vendor's token, as ADR-0102 hands a seat its own cloud
credential, would make every rule above advisory: a token in a box spends,
publishes and changes users without the engine seeing the call, and a vendor
role spans every account it was added to, so even a read token reads accounts
outside the seat's scope, and earnings are financial. Not every vendor can
give one identity per agent either.

## What this does not decide

Who answers a spend, public or admin act (ADR-0171), how a product signs in to
its vendor, or which accounts a seat may name; each module says those.
