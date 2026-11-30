/**
 * A setup plan card: the engine's steps where they stand, redrawn from the
 * plan route; a step at the vendor with its page, the values to copy and its
 * check; a key as a hand-off that carries no value; and a stopped plan.
 */

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type { AssistantSetupPlanCard } from "~/contract/assistant.ts";

const call = vi.hoisted(() => vi.fn());

vi.mock("~/protocol/assistant.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/protocol/assistant.ts")>()),
  call,
}));

const { Announcer } = await import("@crewlethq/ui");
const { Router } = await import("~/app/router.tsx");
const { CardBlock } = await import("./blocks.tsx");

afterEach(() => {
  cleanup();
  call.mockReset();
});

const users = "https://play.google.com/console/developers/users-and-permissions";

const plan: AssistantSetupPlanCard = {
  setup: "integration",
  kind: "google_play",
  title: "Set up Google Play",
  source: "From Google Play's own setup",
  open: {
    label: "Google Play setup",
    screen: "integration-setup",
    href: "#/company/integrations/google_play?edit=settings",
  },
  stopped: false,
  steps: [
    {
      id: "step-1",
      title: "Connect Google Cloud first",
      where: "Crewlet",
      kind: "first",
      state: "done",
    },
    {
      id: "enabled",
      title: "Turn Google Play on",
      where: "Crewlet",
      kind: "form",
      state: "done",
      field: "enabled",
      value: "true",
      value_said: "On",
    },
    {
      id: "reader",
      title: "Invite the company reader",
      where: "Play Console",
      kind: "outside",
      state: "next",
      field: "reader",
      outside: {
        integration: "google_play",
        place: "users",
        root: "home",
        path: "developers/users-and-permissions",
        declared: true,
        label: ["Play Console", "Users and permissions"],
        url: users,
        host: "play.google.com",
      },
      copy: [
        { label: "Email to invite", value: "reader@acme-id.iam.gserviceaccount.com" },
        { label: "Permission to give", value: "View app information" },
      ],
    },
    {
      id: "api_key",
      title: "API key",
      where: "Crewlet",
      kind: "hand_off",
      state: "waiting",
      field: "api_key",
    },
    {
      id: "step-5",
      title: "Invite each agent's account",
      where: "Play Console",
      kind: "outside",
      state: "optional",
    },
  ],
};

const on = {
  approve: () => {},
  decline: () => {},
  prepareAgain: () => {},
  openHere: () => {},
  ask: () => {},
  undo: () => {},
};

function draw(card: AssistantSetupPlanCard = plan) {
  return render(
    <Router>
      <Announcer label="Announcements" />
      <CardBlock
        event={{
          card_id: "plan-1",
          message_id: "m",
          card: { type: "setup_plan", setup_plan: card },
        }}
        local={undefined}
        on={on}
        opened={false}
      />
    </Router>,
  );
}

test("the plan is redrawn from its route, its outside step carrying the page, the values and a check", async () => {
  call.mockImplementation(async (route: string) => {
    if (route === "GET /assistant/cards/{id}/plan") return plan;
    if (route === "POST /assistant/cards/{id}/plan/check") {
      return {
        ...plan,
        steps: plan.steps.map((s) =>
          s.id === "reader"
            ? {
                ...s,
                state: "failed",
                check: { outcome: "missing", said: "The reader reaches no app yet.", at: "" },
              }
            : s,
        ),
      };
    }
    throw new Error(`unexpected ${route}`);
  });
  draw();
  await waitFor(() =>
    expect(call).toHaveBeenCalledWith("GET /assistant/cards/{id}/plan", null, { id: "plan-1" }),
  );
  expect(screen.getByText("2 of 4 steps done · From Google Play's own setup")).toBeTruthy();
  expect(screen.getByRole("link", { name: /Open in new tab/ }).getAttribute("href")).toBe(users);
  expect(screen.getByText("reader@acme-id.iam.gserviceaccount.com")).toBeTruthy();
  fireEvent.click(screen.getAllByRole("button", { name: "I've done it, check" })[0]!);
  expect(await screen.findByText("The reader reaches no app yet.")).toBeTruthy();
  const [, body, options] = call.mock.calls.find(
    ([r]) => r === "POST /assistant/cards/{id}/plan/check",
  )!;
  expect(body).toMatchObject({ step: "reader" });
  expect(options.opKey).toBeTruthy();
  expect(screen.getByRole("button", { name: "Check again" })).toBeTruthy();
});

test("a key is a hand-off that shows no value and asks nothing of the model", async () => {
  call.mockResolvedValue({
    ...plan,
    steps: plan.steps.map((s) => (s.id === "api_key" ? { ...s, state: "next" as const } : s)),
  });
  draw();
  expect(await screen.findByRole("button", { name: "Show me the field" })).toBeTruthy();
  expect(screen.getByText(/Ask Crewlet never sees the value/)).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Do it" })).toBeNull();
});

test("a stopped plan says so and offers no step", async () => {
  call.mockResolvedValue({ ...plan, stopped: true });
  draw();
  expect(await screen.findByText("Plan stopped")).toBeTruthy();
  expect(screen.queryByRole("button", { name: /check|Skip|Stop plan/i })).toBeNull();
});
