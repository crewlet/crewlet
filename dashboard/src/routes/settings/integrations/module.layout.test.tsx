// A MODULE'S CONNECTION, LAID OUT on a wide screen, a tablet and a phone in
// light and dark: its form, what is left at its app with the secret shown, and
// the name of another account, none of it running out sideways.
import { cleanup, fireEvent, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { useRoute } from "~/app/router.tsx";
import { overflowing } from "~/test/layout.tsx";
import { engineAnswer, mountSettings, stubEngine } from "~/test/settingsScreen.tsx";
import { Integrations } from "./Directory.tsx";
import {
  DESK,
  connectedAs,
  deskAccess,
  deskSetup,
  staffedSetup,
  type Standings,
} from "./moduleFixtures.ts";

function Routed() {
  const { path } = useRoute();
  return <Integrations kind={path[2]} module={path[3]} />;
}

const AGENTS: Standings = { cto: "off", dev: "waiting", qa: "on" };

const LONG = "a-made-up-secret-that-no-phone-shows-on-one-line-of-its-screen-".repeat(3);

function open(hash: string, connected: readonly string[]) {
  stubEngine((call) => {
    const [path] = call.path.split("?");
    if (path === "/modules") {
      return engineAnswer({ modules: [{ ...DESK, connections: connected }] }, 200);
    }
    if (path === "/setup/integrations") {
      const tools = [
        connected.length > 0 ? staffedSetup("desk", AGENTS) : deskSetup("desk", false),
      ];
      return engineAnswer({ tools, external_url: null }, 200);
    }
    if (path === "/setup/integrations/desk/access") {
      return engineAnswer(deskAccess("desk", AGENTS), 200);
    }
    if (path?.startsWith("/secrets/")) return engineAnswer({ value: LONG }, 200);
    return engineAnswer({}, 200);
  });
  mountSettings(<Routed />, { integrations: connectedAs(connected) }, { hash });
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
});
