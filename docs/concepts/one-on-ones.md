# One-on-Ones

A **1:1** is the in-life management tier: a recurring or on-demand coaching conversation between a manager and a report, to review recent work, give feedback, surface blockers and agree on action items. It is **not a subsystem and not a dedicated tool**: it is a usage pattern composing three existing pieces.

| Piece | Role in a 1:1 | Where it lives |
|---|---|---|
| **Scheduler** | fires the recurring 1:1 (the trigger) | [Scheduling](scheduling.md) |
| **Meets** | the live manager↔report conversation | [Meets](meets.md) (`call_meet`) |
| **Conversation sessions** | carries last week's 1:1 into this week's | [Conversation Sessions](conversation-sessions.md) |

The engine ships **no 1:1 code**. An operator provides a schedule and a [playbook](#the-11-playbook).

---

## Why no dedicated tool

A 1:1 is a live conversation between two agents, which a [meet](meets.md) already is: `call_meet` starts a run on the other seat, both talk in their own sessions without ending a turn, and the meet ends with one outcome. A 1:1 tool wrapping it would be a thin alias, like the engine-side `slack_message` or `jira_comment` wrappers the project avoids over third-party MCP tools.

**The conversation stays in the meet; its outcome goes on the work.** Whoever closes the meet posts the outcome where the work lives ([Ending a meet](meets.md#ending-a-meet)).

> **Rule of thumb.** Coaching artifacts (action items, a standing rule that becomes team policy) belong on the work tracker, the knowledge base or chat. The 1:1 *conversation itself* belongs in the meet.

---

## The two triggers

The meet is the same whichever trigger starts it.

### Recurring — a schedule

Put a schedule on the **unit** with the default `each` target. The scheduler fans out **one independent turn per direct member**, each with its own at-most-once ledger, trace and timeout, so a slow report never blocks the others. Each member's turn opens the 1:1 with its manager:

```yaml
units:
  - name: Core
    id: core                      # the unit's key; `name` above is display
    type: team
    lead: cto                     # the lead seat's handle
    schedules:
      - name: weekly-1on1
        cron: "0 14 * * 4"          # 14:00 every Thursday
        # target: each  (default) — every direct member runs its own 1:1
        task: >
          Hold your weekly 1:1 with your manager: call them into a meet with
          call_meet and open with the whole review — what you shipped, where
          you are blocked, and the specific feedback you want. If they cannot
          join, write your half in a direct message to them (or on your 1:1
          work item where the company has no chat) and say the 1:1 is open to
          a meet. Post the action items you agree on where the work lives.
          Follow the "Manager 1:1" playbook page in the team knowledge base.
    roles:
      - name: Engineer A
      - name: Engineer B
```

**The manager does not loop.** The engine does the fan-out (`each`), so there is no long manager turn calling N meets under one timeout. Each report initiates its own 1:1 (a 1:1 belongs to the employee), and each meet starts its own run on the manager's seat, as many at once as the seat has room for ([Calling a meet](meets.md#calling-a-meet)).

> `each` fires to every **direct** member, including a lead that is itself a direct role of the unit (it then 1:1s *its* manager), so everyone gets a 1:1 with their manager at every level. `each` resolves direct roles only, never descendant units, and schedules are not inherited: declare the schedule on each unit that should run it.

### On-demand — the manager initiates

A manager who wants a 1:1 *now* calls the report into a meet with `call_meet` (usually one, no fan-out), framing it as a 1:1. Same conversation, playbook and durability.

---

## Who initiates, and the human-manager case

- **Agent manager ↔ agent report**: a meet. The report calls it on the scheduled path, the manager on-demand; either way the *manager drives the review*, since authority is in the playbook, not in who started it.
- **Human manager ↔ agent report**: people are not called into a meet (`call_meet` refuses a [human seat](humans-in-the-org.md)). The human holds the 1:1 in a **Slack thread / DM**: each reply is a turn, and the thread's session carries the conversation from one to the next. It needs only the human seat in the org chart.

---

## Durability — nothing new to build

Every round of the report's 1:1 is a normal turn, so it leaves what any turn leaves: its record, and the session next week's fire continues. Nothing decides what is kept for it after the turn:

- **Standing directives** ("always get review before merging") are team policy, not memory. A standing rule reaches the team when somebody puts it in the **team docs**, which every member reaches with `search_knowledge`; the bundled `skill:observed_directives` tool skill tells agents to share a team-relevant directive on their broadcast surface.

The meet keeps no transcript beside the sessions and its event rows, and closes after an hour idle ([Ending a meet](meets.md#ending-a-meet)). What persists for the team is its *outcomes*: action items on the work tracker, policy in the knowledge base.

**The report's own kickoff session carries over.** A schedule is a conversation of each seat that runs it, so this week's `weekly-1on1` fire continues the session last week's fire left on the report's seat (its preparation and brief) and is told how that fire ended, for as long as `turn_engine.conversation_session.retention_days` keeps it (thirty days by default, so a weekly 1:1 always does). Every request of its run pays for that context ([Each fire continues the last fire's session](scheduling.md#each-fire-continues-the-last-fires-session)). Which session the manager's run in the meet continues is the meet's rule ([Calling a meet](meets.md#calling-a-meet)).

---

## Bounds

- **Convergence** is the playbook's job: put the substance in the *first* message and wrap up with explicit action items rather than trading one question at a time.
- **Loop safety** is the engine's, twice over. A meet carries at most 16 messages from its members, then closes with no outcome ([Inside a meet](meets.md#inside-a-meet)). Each `call_meet` is charged on the delegation depth (a reply is not), and the turn loop's depth cap stops the chain whatever the LLMs do.
- **Scheduled timeout** bounds only the **kickoff** turn, not the manager's side of the meet, so `timeout_seconds` is not the convergence control.

---

## The 1:1 playbook

The *behavioral contract* (how the report prepares, how the manager gives feedback, the round budget, what to capture) lives as a **knowledge-base page** ([Confluence](../integrations/confluence.md)), the standard home for shared procedures. Both parties reach it through `search_knowledge` and the backend's page-search tools. It is **not** a [Tool Skill](tool-skills.md): tool skills trigger on a tool / MCP-server name and are enforced load-before-use, so a skill keyed on `call_meet` would block *every* meet.

A ready-to-publish playbook ships at
[`examples/nimbus-docs/LEAD/Manager 1-1.md`](https://github.com/crewlet/crewlet/blob/main/examples/nimbus-docs/LEAD/Manager%201-1.md): its `LEAD/` parent directory routes it to the org-wide `LEAD` space every agent can read, and its `# Manager 1:1` H1 becomes the page title. The example runs Doclet, so publish it through your own assistant on
[`/operator/mcp`](../reference/api-endpoints.md#operatormcp--your-own-assistant)
(see [publishing knowledge docs](knowledge-system.md#publishing-knowledge-docs)). On a company that moved its wiki to Confluence,
`crewlet confluence import <company.yaml> examples/nimbus-docs/` does the same (no `trigger:`, so it imports as a knowledge doc). Edit it in the page editor thereafter, no redeploy.

**A 1:1 does not need the page.** The schedule and `call_meet` are the whole mechanism. A company with no knowledge backend runs the same `weekly-1on1` schedule, with the task text carrying the shape of the conversation.

---

## What this is deliberately *not*

- **No 1:1 tool and no 1:1 event.** The conversation rides `call_meet` and is observable through `meet_called`, `meet_message_sent` and `meet_closed`; scheduled 1:1s are identifiable by the `schedule_name` on their `scheduled_task_fired`.
- **No 1:1-specific scheduler primitive.** A 1:1 is a scheduled task like a standup; the fan-out is the generic `each` target.

---

## See also

- [Scheduling](scheduling.md): the `each` / `lead` targets, at-most-once
  delivery, catchup, the per-fire timeout.
- [Meets](meets.md): calling a meet, its limits and its outcome.
- [Agent Runtime](agent-runtime.md#built-in-tools): the other built-in tools.
- [Conversation Sessions](conversation-sessions.md): what a fire's session
  carries into the next.
- [Knowledge System](knowledge-system.md): the `search_knowledge` builtin that
  finds the playbook.
- [Humans in the Org Chart](humans-in-the-org.md): why a human manager's
  1:1 runs over chat, not a meet.
