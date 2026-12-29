/**
 * What Ask Crewlet is told of an open screen that draws a turn: its outline and
 * its title go along with every question, and Ask Crewlet reads no email. So of
 * a turn that held one it is told none of the words the person sees, and of any
 * other turn all that it always was.
 */

import type { ReactElement } from "react";
import { cleanup, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { resetPageContextForTest } from "./context.ts";
import { buildPageView } from "./view.ts";
import type { ExecutorSessionRow } from "~/contract/sessions.ts";
import { Sessions } from "~/routes/agents/seat/Sessions.tsx";
import { Turns as SeatTurns } from "~/routes/agents/seat/Turns.tsx";
import { EventScreen } from "~/routes/live/Event.tsx";
import { ExecutorScreen, Executors } from "~/routes/live/Executors.tsx";
import { TraceScreen } from "~/routes/live/Trace.tsx";
import { TurnScreen } from "~/routes/live/Turn.tsx";
import { Turns } from "~/routes/live/Turns.tsx";
import { orgWith } from "~/routes/agents/seat/mail/rig.tsx";
import { indexOrg } from "~/lib/seats.ts";
import { settled } from "~/test/settle.ts";
import { mountSettings } from "~/test/settingsScreen.tsx";

afterEach(() => {
  cleanup();
  resetPageContextForTest();
  vi.unstubAllGlobals();
  location.hash = "#/";
});

const TURN = "0193f0c2-6a1e-7c55-9d1a-3b6f0e2a4c11";
const TRACE = "4bf92f3577b34da6a3ce929d0e0e4736";
const HELD = "email:0193f0c3-0d5e-7a14-8b2f-61c9e2d0a7f7";
const NOW = Date.now();
const AT = new Date(NOW - 60_000).toISOString();

/** The one word that every place of the turn repeats. */
const WORD = "zebra";

/** The turn's events, its word wherever they hold somebody's, each marked with `held`. */
function events(held: string | undefined) {
  const event = (type: string, payload: Record<string, unknown>) => ({
    id: `${type}-1`,
    type,
    source: "engine",
    actor: "Maya",
    summary: `Maya read ${WORD}`,
    category: "lifecycle",
    trace_id: TRACE,
    span_id: `${type}-s`,
    parent_span_id: "",
    topic: "",
    timestamp: AT,
    ...(held ? { emails: held } : {}),
    payload: { turn_id: TURN, agent_handle: "maya", role: "Maya", ...payload },
  });
  const trigger = { id: "ev-1", type: "external.notification", summary: `A ${WORD} came` };
  return [
    event("agent_turn_started", { trigger }),
    event("executor_launched", { task: `# Feed the ${WORD}`, launch_id: "l-1", harness: "codex" }),
    event("agent_phase_completed", {
      phase: "execute",
      iteration: 1,
      trigger,
      user_prompt: `## The ${WORD}`,
      response: `## Fed the ${WORD}`,
      rounds: [{ round: 1, text: `## Asked the ${WORD}` }],
      tool_executions: [{ name: "read_email", args: { q: WORD }, output: WORD }],
    }),
    event("agent_turn_completed", { trigger, response: `Fed the ${WORD}`, decision: "done" }),
  ];
}

const run = (held: string | undefined) => ({
  turn_id: TURN,
  launch_id: "l-1",
  agent_handle: "maya",
  role: "Maya",
  status: "awaiting_clarification",
  question_waits: true,
  harness: "codex",
  task_description: `# Feed the ${WORD}`,
  question: `May I feed the ${WORD}?`,
  question_context: "",
  audience_handles: [],
  bridge_calls: [],
  body_withheld: false,
  started_at: AT,
  updated_at: AT,
  ...(held ? { emails: held } : {}),
});

const session = (held: string | undefined): ExecutorSessionRow => ({
  turn_id: TURN,
  conversation_key: "chatlet:room:eng",
  work_key: "",
  harness: "codex",
  harness_version: "1.0.0",
  captured_at: AT,
  ended_at: AT,
  ending: { outcome: "completed", decision: "done", delivered: true },
  ask_excerpt: `Feed the ${WORD}`,
  kept: true,
  object_bytes: 1,
  media_bytes: 0,
  summary_kept: false,
  summary_bytes: 0,
  in_progress: false,
  continuable: false,
  ...(held ? { emails: held } : {}),
});

const listed = (held: string | undefined) => ({
  turn_id: TURN,
  role: "Maya",
  started_at: AT,
  ended_at: AT,
  duration_ms: 1,
  complete: true,
  parked: false,
  phases: 1,
  iterations: 1,
  failed: false,
  input_tokens: 1,
  output_tokens: 1,
  total_tokens: 2,
  cache_read_tokens: 0,
  cache_write_tokens: 0,
  summary: `Fed the ${WORD}`,
  ...(held ? { emails: true } : {}),
});

const whole = { complete: true, nodes: [], missing: [] };
const ORG = orgWith("agents.example.com");
const INDEX = indexOrg(ORG as Parameters<typeof indexOrg>[0]);
const MAYA = INDEX.seats.find((s) => s.handle === "maya")!;

/** Every answer the screens below ask for, of a turn that held `held`. */
const answers = (held: string | undefined): Record<string, unknown> => ({
  turn: { turn_id: TURN, events: events(held), truncated: false, nodes: [], coverage: whole },
  trace: { trace_id: TRACE, events: events(held), truncated: false, coverage: whole },
  event: { ...events(held)[2], coverage: whole },
  executors: { runs: [run(held)] },
  turns: { turns: [listed(held)], next: {}, exhausted: true, coverage: whole },
  executor_sessions: { handle: "maya", sessions: [session(held)], read_level: "x", complete: true },
});

const tab = (name: string) => `#/live/turns/${TURN}?tab=${name}`;
const SCREENS: Record<string, { screen: ReactElement; hash: string }> = {
  "a turn's timeline": { screen: <TurnScreen turnId={TURN} />, hash: `#/live/turns/${TURN}` },
  "a turn's transcript": { screen: <TurnScreen turnId={TURN} />, hash: tab("transcript") },
  "a turn's context": { screen: <TurnScreen turnId={TURN} />, hash: tab("context") },
  "a trace": { screen: <TraceScreen traceId={TRACE} />, hash: `#/live/traces/${TRACE}` },
  "an event": {
    screen: <EventScreen eventId="agent_phase_completed-1" />,
    hash: "#/live/events/x",
  },
  "a run": { screen: <ExecutorScreen turnId={TURN} />, hash: `#/live/executors/${TURN}` },
  "the runs": { screen: <Executors />, hash: "#/live/executors" },
  "the turns": { screen: <Turns />, hash: "#/live/turns" },
  "an agent's turns": {
    screen: <SeatTurns seat={MAYA} agent={undefined} now={NOW} />,
    hash: "#/company/org/seats/maya?tab=turns",
  },
  "an agent's sessions": {
    screen: <Sessions seat={MAYA} now={NOW} />,
    hash: "#/company/org/seats/maya?tab=sessions",
  },
};

/** The outline of `name`'s screen once it draws the turn's word. */
async function toldOf(name: string, held: string | undefined): Promise<string> {
  const { screen, hash } = SCREENS[name]!;
  const { asked } = mountSettings(screen, answers(held), { hash, org: ORG });
  await waitFor(() => expect(document.body.textContent, name).toContain(WORD));
  await settled(() => asked.length);
  const told = JSON.stringify(buildPageView(document.body));
  cleanup();
  return told;
}

// Mutation: drop the mark from any one of these screens, or mark a turn that held none.
test.each(Object.keys(SCREENS))("%s tells Ask Crewlet no word of an email", async (name) => {
  expect(await toldOf(name, HELD)).not.toContain(WORD);
  expect(await toldOf(name, undefined)).toContain(WORD);
});
