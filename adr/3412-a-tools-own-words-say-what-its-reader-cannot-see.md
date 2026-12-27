# ADR-3412: A tool's own words say what its reader cannot see

- **Status:** accepted
- **Authority:** `internal/tools`
- **Enforced-by:**
  - `internal/agent/builtin.TestEveryBuiltinsOwnWordsAreShort`
  - `internal/tools/toolschema/toolschematest.TestWordyNamesEachTextOverItsBound`
  - `internal/assistant/catalog.TestEveryAssistantToolsOwnWordsAreShort`
  - `internal/assistant/catalog.TestEveryToolConstructorIsSwept`
  - `internal/advisor/modelpass.TestEveryToolOfTheAdvisorsModelIsShort`
  - `internal/agent/prompts.TestEveryLineTheEngineWritesAModelIsShort`
- **Measured:** a seat offered every built-in tool was sent 166,112 bytes of definitions in each request, for 125 tools, the longest description 2,494 characters. Written this way they are 109,902. Its 22 tools for the work tracker were 58,760 of those bytes, and are 31,695 written this way. Claude Haiku, given the old texts or the new ones and the same situations to act in, chose the same tool in ten of ten. An earlier wording had cost it a required argument twice in thirty, because the text no longer opened by saying it was required.
- **Cost-when-tried:** each text grew by a sentence whenever a call went wrong, and nothing compared the sentence with the ones beside it or with the refusal the tool gives anyway. `comment_on_work_item` came to say four times that an agent's question to a person offers options, and three times that an @-mention with `asks: true` wakes a colleague.
- **Tag-status:** unreleased

## The decision

A first-party tool's description is at most 400 characters, and an argument's at
most 240. What earns that room is what the reader can't work out from the tool's
name, its schema and its refusals. `internal/tools` says what that is.

A model is sent every tool it is offered in every request, so a sentence is paid
for on each call the tool takes no part in. A refusal is paid for once, when it
applies.

The built-in tools are held to both bounds on every surface that serves one, Ask
Crewlet's tools in every turn that offers one, and the Advisor's in every run of
its model.

What the engine writes a model outside a tool, in a prompt, a brief, a
notification or a correction, is held to a description's bound line by line: at
most 400 characters of its own in one.

## Why the obvious alternatives are wrong

**One line for every tool** is too short. A model picks a tool by its
description, and one line has no room for when to use the tool beside it, or for
who is woken. An argument does get one line.

**Loading definitions when they are needed** is each harness's own choice, and
makes none of them shorter once loaded.

**Trimming with no bound** is how the texts got long: one reasonable sentence at a
time.

## What this does not decide

What a tool of somebody else's MCP server says, which is its author's. How long a
standing prompt is: `internal/agent/prompts`, `internal/assistant` and
`internal/advisor/modelpass` hold their own budgets.
