/**
 * Where the dashboard shows email beside its own page: in the list once a company has a domain
 * for it, and on the home only while it is on. That it can't be read is said, never taken for a
 * company without email.
 */

import { act, cleanup, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import type { EmailStatusAnswer } from "~/contract/email.ts";
import { QueryError } from "~/protocol/index.ts";
import { engineAnswer, mountSettings, stubEngine } from "~/test/settingsScreen.tsx";
import { Integrations } from "../Directory.tsx";
import { OFF, OPEN, STOPPED, UNSET, WAITING } from "./fixtures.ts";

beforeEach(() => void stubEngine(() => engineAnswer({}, 200)));
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

/** One app that works, so that the home has something to call good: its row, and the engine's word for it. */
const SSH = {
  row: {
    key: "ssh",
    name: "SSH",
    configured: true,
    provisions: true,
    reconcile: {
      phase: "ready",
      phase_label: "Ready",
      settled: true,
      actionable: false,
      attempts: 1,
      last_attempt_at: null,
      next_attempt_at: null,
      actions: [],
    },
  },
  tool: { key: "ssh", surfaces: ["ssh"], state: "connected", label: "Connected", reason: "" },
};

/** The page at `kind`, "" for the summary, with email as `status` says. */
async function at(
  kind: string,
  status: EmailStatusAnswer | (() => unknown),
  apps: (typeof SSH)[] = [],
): Promise<void> {
  const integrations = {
    integrations: apps.map((a) => a.row),
    tools: apps.map((a) => a.tool),
    traffic_known: true,
  };
  mountSettings(
    <Integrations {...(kind ? { kind } : {})} />,
    { integrations, email_status: status },
    { hash: `#/company/integrations${kind && `/${kind}`}`, org: { timezone: "UTC", roles: [] } },
  );
  await screen.findByRole("link", { name: "Add integration" });
}

const refused = () => Promise.reject(new QueryError("query_failed"));
const line = () => screen.getByRole("navigation", { name: "Integrations" });
const inList = (name: RegExp) => within(line()).queryByRole("link", { name });

test("a company without a domain for email finds it in the Hub and nowhere else", async () => {
  await at("", UNSET);
  expect(await screen.findByText("Nothing is in use yet")).toBeTruthy();
  expect(document.body.textContent).not.toMatch(/email/i);
  cleanup();
  await at("catalog", UNSET);
  const tile = (await screen.findByRole("link", { name: "Email" })).closest("li")!;
  expect(tile.textContent).toContain("An address of its own for every agent");
  expect(tile.textContent).not.toMatch(/Off|In use/);
});

test.each<[string, EmailStatusAnswer, string, string | null]>([
  ["waiting", WAITING, "Waiting", "Email is on, and waits for 2 things"],
  ["on", OPEN, "On", null],
  ["stopped", STOPPED, "Stopped", "Email is stopped: nothing comes in and nothing leaves"],
])(
  "email that is %s is said the same in the list, on its card and in what needs a look",
  async (_, status, word, owed) => {
    await at("", { ...status, enabled: true });
    await screen.findAllByRole("link", { name: "Open Email" });
    const inUse = screen.getByText("In use").closest("section")!;
    const card = within(inUse).getByRole("link", { name: "Email" }).closest("li")!;
    expect(card.textContent).toContain(word);
    expect(inList(/^Email/)!.textContent).toContain(word);
    const look = screen.queryByText("Needs a look")?.closest("section");
    if (owed === null) expect(look).toBeUndefined();
    else expect(look!.textContent).toContain(owed);
  },
);

// ONLY ITS LINE IN THE LIST IS LEFT, with the way back to it. Nothing of it is in use or owed.
test.each<[string, EmailStatusAnswer, string]>([
  ["off", OFF, "Off"],
  ["stopped as well", { ...OFF, stop: STOPPED.stop }, "Stopped"],
])("email that the settings have off, and that is %s, is not in use", async (_, status, word) => {
  await at("", status);
  expect(await screen.findByText("Nothing is in use yet")).toBeTruthy();
  expect(inList(/^Email/)!.textContent).toContain(word);
  expect(screen.queryByText("Needs a look")).toBeNull();
  cleanup();
  await at("catalog", status);
  const tile = (await screen.findByRole("link", { name: "Email" })).closest("li")!;
  expect(tile.textContent).not.toContain(word);
});

describe("while how email stands isn't known", () => {
  const good = () => screen.queryByText(/^All good/);

  test("a question that fails is said, with the way to its page and the stop there", async () => {
    await at("", refused, [SSH]);
    const look = (await screen.findByText("Needs a look")).closest("section")!;
    expect(look.textContent).toContain("How agents’ email stands can’t be read now");
    expect(within(look).getByRole("link", { name: "Open Email" })).toBeTruthy();
    expect(good()).toBeNull();
    expect(inList(/^Email/)!.textContent).toContain("Can’t be read");
    const inUse = screen.getByText("In use").closest("section")!;
    const card = within(inUse).getByRole("link", { name: "Email" }).closest("li")!;
    expect(card.textContent).toContain("Can’t be read");
  });

  test("nothing is called good, or empty, before the first answer", async () => {
    let answer: (status: EmailStatusAnswer) => void = () => {};
    const pending = () => new Promise((resolve) => (answer = resolve));
    await at("", pending, [SSH]);
    expect(await screen.findByText("In use")).toBeTruthy();
    expect(good()).toBeNull();
    expect(inList(/^Email/)).toBeNull();
    await act(async () => answer(UNSET));
    expect(good()).toBeTruthy();
    cleanup();
    await at("", pending);
    expect(screen.queryByText("Nothing is in use yet")).toBeNull();
    await act(async () => answer(UNSET));
    expect(screen.getByText("Nothing is in use yet")).toBeTruthy();
  });

  test("an older answer stays, and is no reason to say that nothing waits", async () => {
    let asked = 0;
    await at("", () => (asked++ === 0 ? OPEN : refused()), [SSH]);
    expect(await screen.findByText(/^All good/)).toBeTruthy();
    await act(async () => void document.dispatchEvent(new Event("visibilitychange")));
    expect(await screen.findByText("How agents’ email stands can’t be read now")).toBeTruthy();
    expect(good()).toBeNull();
    expect(inList(/^Email/)!.textContent).toContain("On");
  });
});
