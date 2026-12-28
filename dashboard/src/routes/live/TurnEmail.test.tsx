/**
 * From a turn to the email that started it: whoever is shown the agent's email is offered the way,
 * and nobody else. Drawn on the turn's own page, over answers in the engine's shape.
 */

import { cleanup, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type { EmailRow } from "~/contract/email.ts";
import { email, id, page } from "~/routes/agents/seat/mail/fixtures.ts";
import { DOMAIN, orgWith, reader } from "~/routes/agents/seat/mail/rig.tsx";
import { settled } from "~/test/settle.ts";
import { mountSettings } from "~/test/settingsScreen.tsx";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import { TurnScreen } from "./Turn.tsx";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "#/";
});

const TURN = "0193f0c2-6a1e-7c55-9d1a-3b6f0e2a4c11";
const AT = "2026-12-28T10:02:00Z";

/**
 * Maya's turn, started by `origin` in the conversation `key`, in a company whose email is at
 * `domain` and that has `kept` of hers. It answers what the page asked.
 */
async function mount(
  viewer: Record<string, unknown>,
  origin: unknown,
  key: string,
  { domain = DOMAIN, kept = [] as EmailRow[] } = {},
) {
  const event = (type: string, payload: Record<string, unknown>) => ({
    id: `${type}-1`,
    type,
    source: "engine",
    actor: "Maya",
    summary: "",
    category: "lifecycle",
    trace_id: "",
    span_id: "",
    parent_span_id: "",
    topic: "",
    timestamp: AT,
    payload: { turn_id: TURN, agent_handle: "maya", role: "Maya", ...payload },
  });
  const { asked } = mountSettings(
    <TurnScreen turnId={TURN} />,
    {
      email_messages: page(kept),
      turn: {
        turn_id: TURN,
        events: [
          event("agent_turn_started", {}),
          event("agent_phase_completed", {
            phase: "execute",
            iteration: 1,
            conversation_key: key,
            trigger: {
              id: "ev-1",
              type: "email",
              integration: "email",
              summary: "An email",
              origin,
            },
          }),
        ],
        truncated: false,
        nodes: [],
      },
    },
    { hash: `#/live/turns/${TURN}?tab=context`, viewer, org: orgWith(domain) },
  );
  await screen.findByRole("link", { name: "the trigger →" });
  await settled(() => asked.length);
  return asked;
}
const way = () => screen.queryByRole("link", { name: "the email →" });
const FROM_TOM = { kind: "email", id: id(3), reason: "outsider" };

test("a lead and an administrator are led to the conversation on the agent's Mail tab", async () => {
  for (const viewer of [ADMIN_VIEWER, reader("jane")]) {
    await mount(viewer, FROM_TOM, `email:${id(1)}`);
    expect((await screen.findByRole("link", { name: "the email →" })).getAttribute("href")).toBe(
      `#/company/org/seats/maya?tab=mail&email=${id(1)}`,
    );
    cleanup();
  }
});

// WHO IS NOT SHOWN THE TAB IS SHOWN NO WAY TO IT. Mutation: drop the right from the link.
test("a colleague who doesn't lead the agent is offered no way", async () => {
  await mount(reader("bo"), FROM_TOM, `email:${id(1)}`);
  expect(way()).toBeNull();
});

// WHILE EMAIL IS OFF an agent's page has a Mail tab for an administrator alone, and only where
// emails of the agent are left: a link to a tab that isn't there lands on another one without a word.
// Mutation: ask only who may read, or whether they are an administrator.
test("while email is off only an administrator is led there, and only while the tab is", async () => {
  const kept = [email()];
  for (const [viewer, left, led] of [
    [reader("jane"), kept, false],
    [ADMIN_VIEWER, [], false],
    [ADMIN_VIEWER, kept, true],
  ] as const) {
    await mount(viewer, FROM_TOM, `email:${id(1)}`, { domain: "", kept: [...left] });
    expect(way() !== null, `${viewer.login}, ${left.length} kept`).toBe(led);
    cleanup();
  }
});

test("a turn that no email started has none, and asks for none", async () => {
  const origin = { kind: "chat_message", id: "m-1" };
  const asked = await mount(ADMIN_VIEWER, origin, "chatlet:room:eng", { domain: "" });
  expect(way()).toBeNull();
  expect(asked).not.toContain("email_messages");
});
