/** Where the dashboard shows email beside its own page: only once a company has a domain for it. */

import { cleanup, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { EmailStatusAnswer } from "~/contract/email.ts";
import { engineAnswer, mountSettings, stubEngine } from "~/test/settingsScreen.tsx";
import { Integrations } from "../Directory.tsx";
import { OFF, OPEN, STOPPED, UNSET, WAITING } from "./fixtures.ts";

beforeEach(() => void stubEngine(() => engineAnswer({}, 200)));
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

/** The page at `kind`, "" for the summary, with email as `status` says. */
async function at(kind: string, status: EmailStatusAnswer): Promise<void> {
  mountSettings(
    <Integrations {...(kind ? { kind } : {})} />,
    { integrations: { integrations: [], traffic_known: true }, email_status: status },
    { hash: `#/company/integrations${kind && `/${kind}`}`, org: { timezone: "UTC", roles: [] } },
  );
  await screen.findByRole("link", { name: "Add integration" });
}

const line = () => screen.getByRole("navigation", { name: "Integrations" });

test("a company without a domain for email finds it in the store and nowhere else", async () => {
  await at("", UNSET);
  expect(await screen.findByText("Nothing is in use yet")).toBeTruthy();
  expect(document.body.textContent).not.toMatch(/email/i);
  cleanup();
  await at("store", UNSET);
  const tile = (await screen.findByRole("link", { name: "Email" })).closest("li")!;
  expect(tile.textContent).toContain("An address of its own for every agent");
  expect(tile.textContent).not.toMatch(/Off|In use/);
});

test.each<[string, EmailStatusAnswer, string, string | null]>([
  ["off", OFF, "Off", null],
  ["waiting", WAITING, "Waiting", "Email is on, and waits for 2 things"],
  ["on", OPEN, "On", null],
  ["stopped", STOPPED, "Stopped", "Email is stopped: nothing comes in and nothing leaves"],
])(
  "email that is %s is said the same in the list, on its card and in what needs a look",
  async (_, status, word, owed) => {
    await at("", status);
    await screen.findAllByRole("link", { name: "Open Email" });
    const inUse = screen.getByText("In use").closest("section")!;
    const card = within(inUse).getByRole("link", { name: "Email" }).closest("li")!;
    expect(card.textContent).toContain(word);
    expect(within(line()).getByRole("link", { name: /^Email/ }).textContent).toContain(word);
    const look = screen.queryByText("Needs a look")?.closest("section");
    if (owed === null) expect(look).toBeUndefined();
    else expect(look!.textContent).toContain(owed);
  },
);
