/**
 * A model's own page: who runs on it by category with backups said apart, one
 * empty state, the engine's condition with the action that fixes it, a host
 * sign-in that stays on the page, and a member's reading with no action or
 * credential in it.
 */

import { waitFor, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { Router } from "~/app/router.tsx";
import { fmtDateTime } from "~/lib/format.ts";
import type { ModelEntry, ModelUse } from "~/protocol/models.ts";
import { EntryPage, whoRuns } from "./EntryPage.tsx";
import { apiKeyEntry, modelsData, modelsDoc, seat } from "~/routes/settings/models/fixtures.ts";

vi.mock("./api.ts", () => ({ checkHostLogin: vi.fn() }));

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

const SEATS = [seat("backend-engineer", "Backend Engineer"), seat("qa", "QA"), seat("pm", "PM")];

const USED_BY: ModelUse[] = [
  { seat: "backend-engineer", job: "executor", position: 0 },
  { seat: "backend-engineer", job: "intake", position: 0 },
  { seat: "qa", job: "intake", position: 0 },
  { seat: "pm", job: "executor", position: 1 },
  { assistant: "chat", position: 0 },
];

function page(entry: Partial<ModelEntry> & Pick<ModelEntry, "key">, admin = true) {
  const data = modelsData({
    entries: [apiKeyEntry(entry), apiKeyEntry({ key: "other" })],
    admin,
    seats: SEATS,
  });
  const onFlow = vi.fn();
  render(
    <Router>
      <EntryPage model={data.models[0]!} data={data} onFlow={onFlow} />
    </Router>,
  );
  return onFlow;
}

test("who runs on it is grouped by category, a backup apart", () => {
  const who = whoRuns(USED_BY);
  expect(who.categories.map((c) => c.category)).toEqual(["coding", "routines"]);
  const coding = who.categories[0]!;
  expect(coding.runs.map((s) => s.seat)).toEqual(["backend-engineer"]);
  expect(coding.backups.map((s) => s.seat)).toEqual(["pm"]);
  const routines = who.categories[1]!;
  expect(routines.runs).toEqual([
    { seat: "backend-engineer", jobs: ["intake"], whole: true },
    { seat: "qa", jobs: ["intake"], whole: true },
  ]);
  expect(who.assistant).toBe(true);
  expect(who.seats).toBe(3);
});

test("the card names seats by their names and says the Dashboard Assistant once", () => {
  page({ key: "sonnet", used_by: USED_BY });
  const list = screen.getByRole("list", { name: "Who runs on sonnet" });
  // Once under each category it runs: coding, and routines.
  const links = within(list).getAllByRole("link", { name: /Backend Engineer/ });
  expect(links).toHaveLength(2);
  expect(links[0]!.getAttribute("href")).toContain("backend-engineer");
  expect(list.textContent).toContain("Backup for PM.");
  expect(list.textContent).toContain("Ask Crewlet runs on it.");
  expect(list.textContent).not.toMatch(/backend-engineer|llm_intake/);
});

// QA M12: one empty state, no headed table, the assistant on a line of its own.
test("a model no seat uses says so once, with the assistant beside it", () => {
  page({ key: "assistant", used_by: [{ assistant: "chat", position: 0 }] });
  expect(screen.queryByRole("table")).toBeNull();
  expect(screen.getByText(/No seat uses/).textContent).toBe("No seat uses assistant.");
  expect(screen.getByText("Ask Crewlet runs on it.")).toBeDefined();
});

// AN ENTRY THAT ONLY EMAIL USES is not one that nobody uses.
test("a model says which checks of email run on it", () => {
  page({ key: "big", used_by: [{ email: "check", position: 0 }] });
  expect(screen.getByText("The check of every email runs on it.")).toBeDefined();
  cleanup();
  page({ key: "sonnet", used_by: [...USED_BY, { email: "second_check", position: 0 }] });
  const list = screen.getByRole("list", { name: "Who runs on sonnet" });
  const row = within(list).getByText("Email").closest("li")!;
  expect(row.textContent).toContain("The second check of an email runs on it.");
});

test("a sitting-out model's Retry now opens the retry flow", () => {
  const onFlow = page({
    key: "default",
    health: "sitting_out",
    sitting_out: {
      until: "2026-10-29T14:00:00Z",
      resets_at: null,
      window: "session",
      said: "You've hit your session limit",
      since: "2026-10-29T09:00:00Z",
      nodes: ["node-1"],
    },
  });
  expect(screen.getByText("Claude Code session limit")).toBeDefined();
  fireEvent.click(screen.getByRole("button", { name: "Retry now…" }));
  expect(onFlow).toHaveBeenCalledWith("retry", "default", undefined);
});

// QA M4: a failure older than the credential stored after it is not the news.
test("a refusal from before the last stored credential is not shown as the cause", () => {
  page({
    key: "sonnet",
    health: "rejected",
    last_failure: {
      kind: "auth",
      at: "2026-09-01T00:00:00Z",
      said: "401 invalid x-api-key",
      node: "node-1",
    },
  });
  expect(screen.getAllByText("The API key was refused")).not.toHaveLength(0);
  expect(screen.queryByText(/401 invalid x-api-key/)).toBeNull();
});

// THE HARNESS'S OWN WORDS ARE A QUOTATION, attributed to it by name: they read
// "Vendor said: Not logged in · Please run /login" in the mono face, naming
// nobody a reader knows and setting a sentence as a value to copy. Mutation:
// draw them in the mono face again and the case fails.
test("a refusal's own words are quoted and named for the harness that said them", () => {
  page({
    key: "default",
    health: "rejected",
    last_failure: {
      kind: "auth",
      at: "2026-10-29T09:00:00Z",
      said: "Not logged in · Please run /login",
      node: "node-1",
    },
  });
  const quoted = screen.getAllByText("Claude Code answered “Not logged in · Please run /login”");
  expect(quoted.length).toBeGreaterThan(0);
  for (const el of quoted) expect(el.className).not.toMatch(/mono/);
  expect(document.body.textContent).not.toContain("Vendor said");
});

// A refusal's time sits in its sentence, in words, with the exact instant on hover.
test("a refusal says when, in words, on the node that was refused", () => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-10-29T12:00:00Z"));
  page({
    key: "default",
    health: "rejected",
    last_failure: { kind: "auth", at: "2026-10-29T09:00:00Z", said: "", node: "node-1" },
  });
  const line = screen.getByText(/^Refused/);
  expect(line.textContent).toMatch(/^Refused 3 hours ago on node-1\. /);
  const time = line.querySelector("time")!;
  expect(time.getAttribute("title")).toBe(fmtDateTime("2026-10-29T09:00:00Z"));
});

// QA Minor 12: nothing is edited, so a host sign-in stays on the page.
test("a host sign-in moves to the sign-in card rather than opening the wizard", () => {
  const onFlow = page({
    key: "default",
    health: "no_sign_in",
    sign_in: {
      ...apiKeyEntry({ key: "default" }).sign_in,
      route: "credentials",
      mode: "subscription",
      variable: null,
      host_logins: [
        {
          node: "node-1",
          state: "signed_out",
          method: null,
          account: null,
          checked_at: "2026-10-29T09:00:00Z",
          command: "crewlet llm login default",
        },
      ],
    },
  });
  const card = document.getElementById("models-sign-in")!;
  expect(within(card).getByText("crewlet llm login default")).toBeDefined();
  fireEvent.click(screen.getByRole("button", { name: "Sign in on the host" }));
  expect(onFlow).not.toHaveBeenCalled();
  expect(document.activeElement).toBe(card);
});

// QA Minor 12, from elsewhere: the list's or an alarm's host sign-in arrives
// as `?focus=host-login` and lands on the sign-in card, once.
test("a host sign-in asked for elsewhere arrives on the sign-in card", async () => {
  location.hash = "#/settings/models/default?focus=host-login";
  page({
    key: "default",
    health: "no_sign_in",
    sign_in: { ...apiKeyEntry({ key: "default" }).sign_in, route: "credentials", variable: null },
  });
  const card = document.getElementById("models-sign-in")!;
  await waitFor(() => expect(document.activeElement).toBe(card));
  await waitFor(() => expect(location.hash).not.toContain("focus="));
  location.hash = "#/";
});

test("a member reads the condition with no action, no credential's name and no vendor sentence", () => {
  page(
    {
      key: "sonnet",
      health: "rejected",
      used_by: USED_BY,
      last_failure: {
        kind: "auth",
        at: "2026-10-29T09:00:00Z",
        said: "401 invalid x-api-key",
        node: "node-1",
      },
    },
    false,
  );
  expect(screen.queryAllByRole("button")).toHaveLength(0);
  expect(document.body.textContent).not.toMatch(/ANTHROPIC_API_KEY|401 invalid|Vendor said/);
  expect(screen.getByRole("list", { name: "Who runs on sonnet" })).toBeDefined();
});

// A SEAT THAT RUNS EVERY JOB on the model is said once, under Everything,
// rather than once under each category; a seat that splits its jobs is
// listed where it runs.
test("a seat running every job on the model is named once, under Everything", () => {
  const every: ModelUse[] = [
    ...(["executor", "review", "intake"] as const).map((job) => ({
      seat: "qa",
      job,
      position: 0,
    })),
    { seat: "pm", job: "executor", position: 0 },
  ];
  const who = whoRuns(every);
  expect(who.everything).toEqual(["qa"]);
  expect(who.categories.map((c) => [c.category, c.runs.map((r) => r.seat)])).toEqual([
    ["coding", ["pm"]],
  ]);
  page({ key: "sonnet", used_by: every });
  const list = screen.getByRole("list", { name: "Who runs on sonnet" });
  expect(within(list).getAllByRole("link", { name: /QA/ })).toHaveLength(1);
  expect(list.textContent).toContain("Everything");
});

// ONLY A HARNESS WITH AN AUTO MODE SAYS WHETHER IT IS ON, as the wizard offers it.
test("the limits say auto mode as the model's entry sets it, and nothing of it on another harness", () => {
  const said = (harness: string, entry: Record<string, unknown>) => {
    cleanup();
    const data = modelsData({
      entries: [apiKeyEntry({ key: "m", harness })],
      doc: modelsDoc({ m: { harness, ...entry } }),
      seats: SEATS,
    });
    render(
      <Router>
        <EntryPage model={data.models[0]!} data={data} onFlow={() => {}} />
      </Router>,
    );
    return screen.queryByText("Auto mode", { selector: "dt" })?.nextElementSibling?.textContent;
  };
  expect(said("claude-code", { auto_mode: true })).toBe("On");
  expect(said("claude-code", {})).toBe("On");
  expect(said("claude-code", { auto_mode: false })).toBe("Off");
  expect(said("codex", {})).toBeUndefined();
});

// WHICH CALLS ARE COUNTED, where they spent nothing: every call made is
// counted, a refused or failed one included, as Token spend counts it, and
// "Calls 945, Tokens 0" with nothing under it read as a fault of the page.
test("a model's usage says its calls spent nothing where they did", () => {
  page({ key: "default", usage: { days: 7, calls: 945, total_tokens: 0 } });
  const usage = screen.getByText("Usage, last 7 days").closest(".crewlet-card") as HTMLElement;
  expect(usage.textContent).toContain("945");
  expect(usage.textContent).toContain(
    "None of them spent tokens. A call that is refused or fails is counted and spends no tokens.",
  );
  cleanup();
  page({ key: "default", usage: { days: 7, calls: 40, total_tokens: 900_000 } });
  const spent = screen.getByText("Usage, last 7 days").closest(".crewlet-card") as HTMLElement;
  expect(spent.textContent).not.toContain("None of them spent tokens");
});
