# Words

What Crewlet calls its things, for whoever runs it and whoever writes it: pages, settings, commands, routes, tools and docs. The older words on the right still stand in many places; [below](#where-an-older-word-stays) is where they stay.

| Word | What it is | Not | Held |
|---|---|---|---|
| platform | What somebody runs, with everything in it. In a sentence, best its own name | company | company |
| team | People and agents who work together, with a lead. A team can stand in a team | unit, department | unit |
| agent | Who works by itself, in a team | seat, role | seat |
| person | A human who signs in | seat, user, human | seat |
| lead, member, viewer | What a person is in a team | manager | |
| session | One line of work with an agent, from the first message on | run, turn, conversation | |
| sign-in | Being signed in in a browser | session | |
| sandbox | Where an agent's run works | box | box |
| project | What tasks belong to | | |
| node | A machine that Crewlet runs on | | |
| tool server | What gives agents tools over MCP | | |
| workflow | What runs by itself, at a time or after an event | schedule | |

**Held** is what a check of every pull request refuses, in the singular and the plural: in a new setting, flag, command, route, API question, tool or argument, and in a sentence of the dashboard. No check reads the fields of an answer, an error's code, or a parameter of a route that is no question: a new one follows this page all the same. The other words can be right in one sentence and wrong in the next, so a reviewer judges them by this page.

## Where an older word stays

In names nobody writes or presses: in the source, database tables, records, events, metrics, the variables inside a sandbox, and the log lines that hold them. So the table is also how to read a log: a `seat` there is an agent or a person's place in a team, a `unit` a team, a `box` a sandbox, and the `company` the platform.

## "Company" for a real one

"Company" is right where a real company is meant: "somebody outside the company", "the company's own domain". The check of the dashboard knows these two. Where it refuses another that is right, add the phrase to `KEPT` in `dashboard/src/app/copy.test.ts`, with why.

## How a name is made

| | For example |
|---|---|
| A setting or a tool | `platform_agent` |
| A route | `/teams/{key}/tools` |
| A parameter | `?team=` |
| A choice between places | `scope: team` or `scope: platform` |

## A word that isn't here

A change that brings a thing with a name of its own adds its row. Where you need a word and find none, ask for one in the pull request.
