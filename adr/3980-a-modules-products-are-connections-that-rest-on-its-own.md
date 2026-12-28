# ADR-3980: A module's products are connections that rest on its own

- **Status:** accepted
- **Authority:** `internal/module`
- **Enforced-by:**
  - `internal/module.TestAProductIsReadWithItsModule`
  - `internal/module.TestAWrongProductIsRefusedWhereItStands`
  - `internal/config.TestAProductIsHeldToWhatItRestsOn`
  - `internal/module/call.TestAProductSignsInAsItsModuleDoes`
  - `internal/module/ask.TestAProductKeepsNothingAtItsModule`
  - `internal/module/asks.TestAProductIsAgreedToByItself`
  - `internal/api/setupapi.TestWhatProductsRestOnStays`
  - `internal/engine.TestADisconnectOfWhatProductsRestOnTakesNothingAway`
  - `internal/engine.TestAProductsPassIsHeldWithItsModules`
  - `internal/module/connection.TestAProgramIsToldWhereElseItsAgentIs`
- **Tag-status:** unreleased

## The decision

Some vendors sell several products behind one sign-in: seven of Google's, two of
Atlassian's. One module holds them all. It has a definition of its own, for what the
products share, and one for each product, in the same package and on the same version.

**A product is connected by itself, and its connection is an ordinary one.** It has a
name, a page, approvers, settings, agents, levels, tools and an address for its events.
Whatever the engine does for a connection it does for this one, by the same code.

**It rests on another connection, its base**, which is one to the module itself. From the
base it reads what the company answered and what the engine keeps for the company there,
and signs its own requests with it, to its own hosts. It keeps nothing there, and nothing
an agent has there is read.

**A base outlasts what rests on it.** The settings refuse a change that would leave a
product without one, and a disconnect is refused before anything is taken away at the
vendor: a product's own teardown signs in with the base's credential.

**A company agrees to each product by itself.** What a module asks for is told apart from
what its products do, before the install and again where an update adds to any of them.

**Two products may share an agent's account at the vendor.** The engine works at one of
them at a time, the base among them, and says with each question where else the agent is.
So the program makes the account for the first, finds it for the next, and deletes it with
the last.

## Why the obvious alternatives are wrong

**One connection with a part for each product.** An agent would need a level, a scope and
grants for each part, and so would every table, route, page and tool that knows one
connection of an agent's. Turning one product off would be a new thing beside a
disconnect.

**A module for each product, each with the whole sign-in.** The company would hand the
same administrator's key to seven modules and renew it in seven places, and two of them
would make an account each for one agent at one vendor.

**A module for each product, with one of them as the base.** Then a module depends on
another, on a version of it, and on a key in it that its author may rename. One package
has one version, and its parts are read and refused together.

**All products in one file.** Seven products' settings, events and tools are a file no
person reads before agreeing to it, and a mistake is reported at line 3,000.

## What this does not decide

Which products share an account, which is their program's to know. One webhook whose events
belong to two products: each has an address of its own.
