/**
 * A module nobody here has heard of, followed as an administrator follows it:
 * from its own page to the form, to what is left at its app, to its line in the
 * list. Everything the page says of it is in the answers below, and nothing in
 * the dashboard names it.
 */

import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type { IntegrationsAnswer } from "~/contract/integrations.ts";
import type { ModuleRow } from "~/contract/modules.ts";
import type { SetupRequirement, SetupToolState } from "~/contract/setup.ts";
import { useRoute } from "~/app/router.tsx";
import { engineAnswer, mountSettings, stubEngine, type EngineCall } from "~/test/settingsScreen.tsx";
import { Integrations } from "./Directory.tsx";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "";
});

const INSTALLED: ModuleRow = {
  name: "desk",
  title: "Acme Desk",
  summary: "A support desk nobody runs.",
  category: "support",
  source: "",
  version: "1.0.0",
  digest: `sha256:${"a".repeat(64)}`,
  asks: { hosts: [], secrets: [], box: [], events: [], tools: [], servers: [] },
  connections: [],
  logo: "",
  readme: "",
  licence: "",
};

const field = (name: string, over: Partial<SetupRequirement>): SetupRequirement =>
  ({
    field: name,
    label: name,
    kind: "text",
    config_path: `integrations.desk.settings.${name}`,
    required: false,
    present: false,
    resolved: null,
    ...over,
  }) as SetupRequirement;

/** What the engine answers for the module, connected as `key` or not at all. */
function setup(key: string, connected: boolean): SetupToolState {
  return {
    key,
    configured: connected,
    enabled: connected,
    satisfied: connected,
    form_complete: connected,
    agents_waiting: [],
    can_provision: true,
    requirements: [
      field("connection.module", {
        label: "Module",
        config_path: `integrations.${key}.module`,
        hidden: true,
        default: "desk",
        ...(connected ? { present: true, value: "desk" } : {}),
      }),
      field("plan", {
        label: "Plan",
        kind: "choice",
        connect: true,
        default: "team",
        choices: [
          { value: "team", label: "Team", with: { page: "api" } },
          { value: "pro", label: "Pro", with: { page: "api-pro" } },
        ],
        ...(connected ? { present: true, value: "pro" } : {}),
      }),
    ],
    ...(connected ? { public_url: `https://crewlet.example.com/webhooks/${key}` } : {}),
    module: {
      name: "desk",
      version: "1.0.0",
      title: "Acme Desk",
      category: "support",
      announce: [
        {
          id: "webhook-1",
          done: false,
          text: [
            { text: "On the {plan} plan, add the address under " },
            { text: "Webhooks", url: "https://desk.example.com/{plan.page}" },
          ],
        },
      ],
      kept: [
        { label: "Team", made: false, value: "Support", secret_name: "", present: true },
        {
          label: "Signing secret",
          made: true,
          secret_name: "MODULE_DESK__SIGNING_SECRET",
          present: true,
        },
      ],
    },
  };
}

function answerOf(keys: readonly string[]): IntegrationsAnswer {
  return {
    integrations: keys.map((key) => ({
      key,
      configured: true,
      inbound: 0,
      module: "desk",
      title: "Acme Desk",
      reconcile: { phase: "ready" },
    })),
    tools: keys.map((key) => ({
      key,
      surfaces: [key],
      state: "connected" as const,
      label: "Connected",
      reason: "",
    })),
    traffic_known: true,
    traffic_since: null,
  } as IntegrationsAnswer;
}

function Routed() {
  const { path } = useRoute();
  return <Integrations kind={path[2]} module={path[3]} />;
}

async function open(
  hash: string,
  connected: readonly string[],
  secret: () => Response = () => engineAnswer({ value: "made-up-secret" }, 200),
): Promise<EngineCall[]> {
  const keys = [...new Set(["desk", ...connected])];
  const calls = stubEngine((call) => {
    const [path] = call.path.split("?");
    if (path === "/modules") {
      return engineAnswer({ modules: [{ ...INSTALLED, connections: connected }] }, 200);
    }
    if (path === "/setup/integrations") {
      const tools = keys.map((key) => setup(key, connected.includes(key)));
      return engineAnswer({ tools, external_url: null }, 200);
    }
    if (path === "/setup/integrations/taken") {
      const problems = [{ path: "integrations.taken", message: "is a connection already" }];
      return engineAnswer({ error: "validation_error", problems }, 400);
    }
    if (path === "/setup/integrations/desk_eu") return engineAnswer(setup("desk_eu", false), 200);
    if (path?.startsWith("/secrets/")) return secret();
    if (path?.endsWith("/inputs")) return engineAnswer({ revision_id: "r2" }, 200);
    return engineAnswer({}, 200);
  });
  mountSettings(<Routed />, { integrations: answerOf(connected) }, { hash });
  await act(async () => {});
  return calls;
}

const PAGE = "#/company/integrations/desk";
const list = () => screen.findByRole("navigation", { name: "Integrations" });

// THE MODULE'S PAGE IS WHERE A PERSON LEARNS IT IS NOT SET UP, so the way into
// the form is there.
test("a module nobody connected is set up from its own page", async () => {
  await open("#/company/integrations/store/desk", []);
  const link = await screen.findByRole("link", { name: "Set up" });
  expect(link.getAttribute("href")).toBe(`${PAGE}?edit=settings`);
});

// THE HIDDEN FIELD MAKES THE CONNECTION: without it, a module that asks for
// nothing could never be connected. Mutation: leave a hidden field's default
// out of the save and this is red.
test("Connect with every box left as it is says which module it is to", async () => {
  const calls = await open(`${PAGE}?edit=settings`, []);
  fireEvent.click(await screen.findByRole("button", { name: "Connect" }));
  await waitFor(() =>
    expect(calls.find((c) => c.path.endsWith("/inputs"))?.body).toMatchObject({
      values: { "connection.module": "desk" },
    }),
  );
});

test("a connected module says what is left at its app, in its own words", async () => {
  await open(PAGE, ["desk"]);
  const left = (await screen.findByRole("heading", { name: "At Acme Desk" })).closest("section")!;
  expect(left.textContent).toContain("On the pro plan, add the address under");
  expect(within(left).getByRole("link", { name: /Webhooks/ }).getAttribute("href")).toBe(
    "https://desk.example.com/api-pro",
  );
  expect(left.textContent).toContain("https://crewlet.example.com/webhooks/desk");
  expect(left.textContent).toContain("Support");
  expect(screen.queryByRole("tab", { name: /Agents/ })).toBeNull();
});

// A SECRET IS READ ON A PRESS AND NEVER BEFORE, since each reading is logged.
test("a made secret is asked for on a press alone, and hidden again on the next", async () => {
  const calls = await open(PAGE, ["desk"]);
  const show = await screen.findByRole("button", { name: "Show Signing secret" });
  const reveals = () => calls.filter((c) => c.path.startsWith("/secrets/MODULE_"));
  expect(reveals()).toEqual([]);
  fireEvent.click(show);
  expect((await screen.findAllByText("made-up-secret")).length).toBeGreaterThan(0);
  expect(reveals().map((c) => c.path)).toEqual([
    "/secrets/MODULE_DESK__SIGNING_SECRET?reveal=true",
  ]);
  fireEvent.click(screen.getByRole("button", { name: "Hide Signing secret" }));
  expect(screen.queryByText("made-up-secret")).toBeNull();
});

test("a refused reading of the secret is said beside it", async () => {
  await open(PAGE, ["desk"], () =>
    engineAnswer({ error: "forbidden", message: "Only an administrator may read it." }, 403),
  );
  fireEvent.click(await screen.findByRole("button", { name: "Show Signing secret" }));
  expect(await screen.findByText(/administrator|Admin/)).toBeTruthy();
  expect(screen.getByRole("button", { name: "Show Signing secret" })).toBeTruthy();
});

test("the list says Not set up until the module is connected, then how each connection is", async () => {
  await open("#/company/integrations", []);
  const before = within(await list()).getByRole("link", { name: /Acme Desk/ });
  expect(before.textContent).toContain("Not set up");
  expect(before.getAttribute("href")).toBe("#/company/integrations/store/desk");
  cleanup();

  await open("#/company/integrations", ["desk", "desk_eu"]);
  const lines = within(await list()).getAllByRole("link", { name: /Acme Desk/ });
  expect(lines.map((l) => l.getAttribute("href"))).toEqual([PAGE, `${PAGE}_eu`]);
  expect(lines[0]!.textContent).toContain("Connected");
  expect(lines[1]!.textContent).toContain("Acme Desk (desk_eu)");
});

// A SECOND ACCOUNT IS A CONNECTION OF ITS OWN, and the engine judges its name.
test("another account asks for a name, then the same form under it", async () => {
  const calls = await open(PAGE, ["desk"]);
  fireEvent.click(await screen.findByRole("button", { name: "Connect another" }));
  const name = await screen.findByRole("textbox", { name: "Name" });
  fireEvent.change(name, { target: { value: "taken" } });
  fireEvent.click(screen.getByRole("button", { name: "Continue" }));
  expect(await screen.findByText(/is a connection already/)).toBeTruthy();

  fireEvent.change(name, { target: { value: "desk_eu" } });
  fireEvent.click(screen.getByRole("button", { name: "Continue" }));
  fireEvent.click(await screen.findByRole("button", { name: "Connect" }));
  await waitFor(() => {
    const saved = calls.find((c) => c.path.includes("/inputs"));
    expect(saved?.path).toBe("/setup/integrations/desk_eu/inputs?module=desk");
    expect(saved?.body).toMatchObject({ values: { "connection.module": "desk" } });
  });
  await waitFor(() => expect(location.hash).toBe(`${PAGE}_eu?module=desk`));
});
