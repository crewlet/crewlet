// A MODULE'S CONNECTION, LAID OUT on a wide screen, a tablet and a phone in
// light and dark: its form, what is left at its app with the secret shown, the
// name of another account and the caps on its agents' spending, none of it
// running out sideways.
import { cleanup, fireEvent, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { useRoute } from "~/app/router.tsx";
import { overflowing } from "~/test/layout.tsx";
import { engineAnswer, mountSettings, stubEngine } from "~/test/settingsScreen.tsx";
import { Integrations } from "./Directory.tsx";
import {
  DESK,
  SPENDING_DESK,
  SUITE,
  connectedAs,
  deskAccess,
  deskSetup,
  staffedSetup,
  suiteSetup,
  type Standings,
} from "./moduleFixtures.ts";

function Routed() {
  const { path } = useRoute();
  return <Integrations kind={path[2]} module={path[3]} />;
}

const AGENTS: Standings = { cto: "off", dev: "waiting", qa: "on" };

const LONG = "a-made-up-secret-that-no-phone-shows-on-one-line-of-its-screen-".repeat(3);

// AN AGENCY'S ACCOUNTS, two of them with caps and all with names a phone breaks.
const ACCOUNTS = Array.from({ length: 30 }, (_, n) => ({
  id: `act_10000000000000000${String(n).padStart(2, "0")}`,
  name: `Client ${n} for a longer-than-usual-name-of-a-company-and-its-second-brand GmbH`,
  currency: "EUR",
}));
const CAPPED = ACCOUNTS.slice(0, 2).map((a) => ({
  account: a.id,
  currency: "EUR",
  per_change: "50000.00",
  daily: "1500000.00",
}));

function open(hash: string, connected: readonly string[], module = DESK) {
  const of = (key: string) => (key === "suite" ? SUITE : module);
  stubEngine((call) => {
    const [path] = call.path.split("?");
    if (path === "/modules") {
      const modules = [module, SUITE].map((m) => ({
        ...m,
        connections: connected.filter((key) => of(key) === m),
      }));
      return engineAnswer({ modules }, 200);
    }
    if (path === "/config") {
      const document = { integrations: { desk: { spend: { accounts: CAPPED } } } };
      return engineAnswer(document, 200, { ETag: '"r1"' });
    }
    if (path === "/setup/integrations") {
      const tools = [
        connected.length > 0 ? staffedSetup("desk", AGENTS) : deskSetup("desk", false),
        suiteSetup("suite", "", true),
      ];
      return engineAnswer({ tools, external_url: null }, 200);
    }
    if (path === "/setup/integrations/desk/access") {
      const offers = module === DESK ? undefined : { spend_accounts: ACCOUNTS };
      return engineAnswer(deskAccess("desk", AGENTS, undefined, offers), 200);
    }
    if (path?.startsWith("/secrets/")) return engineAnswer({ value: LONG }, 200);
    return engineAnswer({}, 200);
  });
  const integrations = connectedAs(connected, (key) => ({
    module: of(key).name,
    title: of(key).title,
  }));
  mountSettings(<Routed />, { integrations }, { hash });
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "";
});

const SIZES = [1440, 768, 390].flatMap((width) =>
  (["light", "dark"] as const).map((theme) => [width, theme] as const),
);

test.each(SIZES)("at %ipx in %s nothing runs out sideways", async (width, theme) => {
  await page.viewport(width, 1000);
  document.documentElement.setAttribute("data-theme", theme);
  open("#/company/integrations/desk?edit=settings", []);
  await screen.findByRole("button", { name: "Connect" });
  expect(overflowing(document.body)).toEqual([]);
  cleanup();

  open("#/company/integrations/desk?tab=settings", ["desk"]);
  fireEvent.click(await screen.findByRole("button", { name: "Show Signing secret" }));
  await screen.findByRole("button", { name: "Hide Signing secret" });
  expect(overflowing(document.body)).toEqual([]);
  fireEvent.click(screen.getByRole("button", { name: "Connect another" }));
  await screen.findByRole("textbox", { name: "Name" });
  expect(overflowing(document.body)).toEqual([]);
  cleanup();

  // ITS AGENTS, one open with what is left for it at the app, then one's form.
  open("#/company/integrations/desk", ["desk"]);
  fireEvent.click(await screen.findByRole("button", { name: "Show QA's Acme Desk details" }));
  fireEvent.click(await screen.findByRole("button", { name: "Show Agent signing secret" }));
  await screen.findByRole("button", { name: "Hide Agent signing secret" });
  expect(overflowing(document.body)).toEqual([]);
  fireEvent.click(screen.getByRole("link", { name: "Set up: Dev" }));
  await screen.findByRole("button", { name: "Save" });
  expect(overflowing(document.body)).toEqual([]);
  cleanup();

  // THE PRODUCTS OF ANOTHER, each with the button that connects it.
  open("#/company/integrations/suite?tab=products", ["suite"]);
  await screen.findByRole("button", { name: "Connect Acme Mail" });
  expect(overflowing(document.body)).toEqual([]);
});

test.each(SIZES)("at %ipx in %s the caps and their form fit", async (width, theme) => {
  await page.viewport(width, 1000);
  document.documentElement.setAttribute("data-theme", theme);
  open("#/company/integrations/desk?tab=settings", ["desk"], SPENDING_DESK);
  fireEvent.click(await screen.findByRole("button", { name: "Set spending caps" }));
  const dialog = await screen.findByRole("dialog");
  await within(dialog).findByRole("combobox", { name: "Find an account" });
  expect(overflowing(document.body)).toEqual([]);
  fireEvent.click(within(dialog).getAllByRole("option")[0]!);
  fireEvent.click(within(dialog).getByRole("button", { name: "Another account" }));
  await within(dialog).findByRole("textbox", { name: "Ad account" });
  expect(overflowing(document.body)).toEqual([]);
});
