/**
 * An OAuth client on the connect form: the engine's redirect
 * URI to copy, the state of what step 1 connects first, and each optional
 * field marked once.
 */

import type { ReactElement, ReactNode } from "react";
import { cleanup, fireEvent, render as rtlRender, screen, waitFor } from "@testing-library/react";
import { LayerHost } from "@crewlethq/ui";
import { afterEach, expect, test, vi } from "vitest";
import { ConsentSignIn, SetupForm } from "./SetupForm.tsx";
import {
  Store,
  type SetupRequirement,
  type SetupStep,
  type SetupToolState,
} from "~/protocol/index.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { healthFrame } from "~/test/health.ts";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import { engineJson } from "~/test/engineAnswer.ts";

const CALLBACK = "https://crewlet.example.com/webhooks/mcp-oauth";

function req(over: Partial<SetupRequirement>): SetupRequirement {
  return {
    field: "f",
    label: "F",
    kind: "text",
    config_path: "",
    required: false,
    present: false,
    resolved: null,
    ...over,
  };
}

/** An installed module as the engine answers it, its client optional. */
function acmeClub(
  over: { url?: string; connected?: boolean; required?: boolean } = {},
): SetupToolState {
  const required = over.required ?? false;
  const prepare: SetupStep[] = [
    {
      id: "step-1",
      text: [{ text: "Connect Acme Cloud first; no project needs preparing." }],
      needs: "acme_cloud",
      needs_name: "Acme Cloud",
      connected: over.connected ?? false,
      done: false,
    },
    {
      id: "step-2",
      text: [{ text: "Make an app in the club's console." }],
      done: false,
    },
  ];
  return {
    key: "acme_club",
    configured: false,
    enabled: false,
    satisfied: true,
    agents_waiting: [],
    prepare,
    requirements: [
      req({
        field: "redirect_uri",
        label: "Authorized redirect URI",
        kind: "redirect",
        required,
        redirect: { url: over.url ?? CALLBACK, key: "api.public.external_url" },
        hint: [
          { text: "Make a " },
          { ui: ["Web application"] },
          { text: " client with this redirect URI." },
        ],
        more: [{ text: "Leave " }, { ui: ["Authorized JavaScript origins"] }, { text: " empty." }],
      }),
      req({
        field: "client_id",
        label: "OAuth client ID",
        kind: "id",
        required,
        config_path: "integrations.acme_club.client_id",
      }),
      req({
        field: "client_secret",
        label: "OAuth client secret",
        kind: "secret",
        required,
        config_path: "integrations.acme_club.client_secret",
      }),
      req({
        field: "token",
        label: "Admin sign-in",
        kind: "consent",
        required,
      }),
    ],
  };
}

/** The frame a form is drawn in: an administrator, the engine raising no notice. */
function Frame({ children }: { children: ReactNode }) {
  const store = new Store();
  store.applyHealth(healthFrame({ nodes: 1 }));
  const socket = {
    query: async (what: string) =>
      what === "viewer"
        ? ADMIN_VIEWER
        : what === "advisor_notices"
          ? { notices: [], unread: [] }
          : {},
    focus: () => {},
  };
  return (
    <ClientContext.Provider value={{ store, socket } as never}>
      <ViewerProvider>
        <LayerHost>{children}</LayerHost>
      </ViewerProvider>
    </ClientContext.Provider>
  );
}

function render(ui: ReactElement): ReturnType<typeof rtlRender> {
  return rtlRender(ui, { wrapper: Frame });
}

function form(tool: SetupToolState) {
  return render(
    <SetupForm
      sections={[{ name: "Acme Club", tool }]}
      title="Acme Club"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
}

/** The steps, opened from the narrow pane's sheet where they are not beside the form. */
function openSteps(): void {
  const sheet = screen.queryByRole("button", { name: "Setup steps" });
  if (sheet) fireEvent.click(sheet);
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

// A SIGN-IN THE CONSENT ROUTE REFUSED IS SAID IN A PERSON'S WORDS: who answered
// where the engine did not, and the engine's sentence for its code where its
// refusal named nothing more, never a gateway's words or the engine's bare
// code (`refusalText`).
// Mutation: say the refusal's `message`, and the gateway's detail and the bare
// code come back.
test.each([
  [
    "a gateway's JSON",
    () =>
      new Response(JSON.stringify({ error: "bad_gateway", detail: "Upstream failed" }), {
        status: 502,
      }),
    "Something in front of the engine answered 502.",
  ],
  [
    "the engine's refusal naming nothing more",
    () => engineJson({ error: "conflict", message: "Save the client first." }, 409),
    "Save the client first.",
  ],
])("a consent sign-in answered with %s says who answered", async (_what, answer, said) => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => answer()),
  );
  render(
    <ConsentSignIn
      kind="acme_club"
      label="Admin sign-in"
      optional={false}
      signedIn={false}
      help={null}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
  expect(await screen.findByText(said)).toBeTruthy();
  expect(screen.queryByText(/Upstream failed|^conflict$/)).toBeNull();
});

test("a sign-in waits for the connection to be saved, and says so", () => {
  const sent = vi.fn();
  vi.stubGlobal("fetch", sent);
  render(
    <ConsentSignIn
      kind="acme_club"
      label="Sign in to Acme Club"
      optional={false}
      signedIn={false}
      first="Connect Acme Club first"
      help={null}
    />,
  );
  const button = screen.getByRole("button", { name: "Sign in" });
  expect(button.getAttribute("aria-disabled") ?? button.hasAttribute("disabled")).toBeTruthy();
  fireEvent.click(button);
  expect(sent).not.toHaveBeenCalled();
  // IN PLAIN SIGHT, beside the button, and not only for whoever points at it.
  expect(button.parentElement?.textContent).toContain("Connect Acme Club first.");
});

// WHO IS SIGNED IN IS THREE ANSWERS: somebody, nobody, and that the engine could not read it,
// which is never told as nobody. Mutation: draw null as false.
test.each([
  ["somebody", true, true, "Sign in again", "Signed in"],
  ["nobody", false, false, "Sign in", null],
  [
    "not known",
    false,
    null,
    "Sign in",
    "Crewlet can’t tell just now whether somebody is signed in.",
  ],
])("%s signed in reads as itself", (_who, present, resolved, button, said) => {
  form({
    ...acmeClub(),
    configured: true,
    requirements: [
      req({ field: "session", label: "Sign in to Acme Club", kind: "consent", present, resolved }),
    ],
  });
  expect(screen.getByRole("button", { name: button })).toBeTruthy();
  const words = ["Signed in", "Crewlet can’t tell just now whether somebody is signed in."];
  expect(words.filter((w) => screen.queryByText(w))).toEqual(said ? [said] : []);
});

// THE ENGINE KNOWS WHAT IS MISSING where a saved connection still can't sign anybody in, and
// its words win over the form's own. Mutation: hold the button back before the connect alone.
test.each([
  ["connected", true, "Give the Client ID on Acme Cloud's page first", true],
  ["not connected yet", false, "Give the Client ID on Acme Cloud's page first", true],
  ["connected, with nothing missing", true, undefined, false],
])("a sign-in at a product that is %s says what comes first", (_what, configured, before, held) => {
  const asked: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: unknown) => {
      asked.push(String(url));
      return engineJson({ error: "conflict", message: "No." }, 409);
    }),
  );
  const club = acmeClub();
  form({
    ...club,
    configured,
    requirements: club.requirements.map((r) => (r.kind === "consent" ? { ...r, before } : r)),
  });
  const button = screen.getByRole("button", { name: "Sign in" });
  if (before) expect(button.parentElement?.textContent).toContain(`${before}.`);
  expect(button.parentElement?.textContent).not.toContain("Connect Acme Club first");
  fireEvent.click(button);
  expect(asked.some((url) => url.endsWith("/consent"))).toBe(!held);
});

test("the redirect URI is the engine's, copied whole, and says what it is built on", () => {
  form(acmeClub());
  expect(screen.getByText(CALLBACK)).toBeTruthy();
  expect(screen.getByRole("button", { name: "Copy Authorized redirect URI" })).toBeTruthy();
  expect(screen.getByText("api.public.external_url")).toBeTruthy();
  expect(screen.getByText(/update it in the client before the next sign-in/)).toBeTruthy();
  // THE WHOLE STEP SHOWN, never behind a disclosure: origins are part of making the client.
  expect(screen.getByText("Authorized JavaScript origins")).toBeTruthy();
});

test("an engine with no public address says so instead of an address", () => {
  form(acmeClub({ url: "" }));
  expect(screen.queryByRole("button", { name: "Copy Authorized redirect URI" })).toBeNull();
  expect(screen.getByText(/This engine has no public address/)).toBeTruthy();
  expect(screen.getByText("api.public.external_url")).toBeTruthy();
});

test("an optional field is marked optional once, a required one not at all", () => {
  const { unmount } = form(acmeClub());
  for (const label of ["OAuth client ID", "OAuth client secret", "Admin sign-in"]) {
    const marks = document.body.textContent?.split(`${label} (optional)`).length ?? 0;
    expect(marks, label).toBe(2);
  }
  expect(document.body.textContent).not.toContain("(optional) (optional)");
  expect(document.body.textContent).not.toContain("Authorized redirect URI (optional)");
  unmount();
  form(acmeClub({ required: true }));
  expect(document.body.textContent).not.toContain("(optional)");
});

test("a step's Acme Cloud not connected is said above the fields and beside the step", () => {
  form(acmeClub({ connected: false }));
  expect(screen.getByText("Connect Acme Cloud first")).toBeTruthy();
  openSteps();
  expect(screen.getByText("Acme Cloud not connected")).toBeTruthy();
  const links = screen.getAllByRole("link", { name: "Open Acme Cloud" });
  expect(links.length).toBe(2);
  for (const link of links)
    expect(link.getAttribute("href")).toBe("#/company/integrations/acme_cloud");
});

test("a connected Acme Cloud is said beside the step and nowhere above the fields", () => {
  form(acmeClub({ connected: true }));
  expect(screen.queryByText("Connect Acme Cloud first")).toBeNull();
  openSteps();
  expect(screen.getByText("Acme Cloud connected")).toBeTruthy();
  expect(screen.queryByRole("link", { name: "Open Acme Cloud" })).toBeNull();
});

// ANOTHER ADDRESS TAKES THE STORED KEY AGAIN: its field says so as soon as the address differs,
// a save waits for it, and the old address takes both back.
// Mutation: ask the engine first, or keep the mark of the save that was held.
test("another address asks for the stored key again", async () => {
  const wrote = vi.fn();
  vi.stubGlobal("fetch", async (_url: string, init?: RequestInit) => {
    if (init?.method === "POST") wrote(init.body);
    return engineJson({}, 200);
  });
  const tool = acmeClub({ connected: true });
  form({
    ...tool,
    configured: true,
    requirements: [
      req({
        field: "url",
        label: "Address",
        kind: "url",
        value: "https://old.example.com",
        keys_of: ["Engineer"],
      }),
      req({
        field: "key",
        label: "Access token",
        kind: "secret",
        required: true,
        present: true,
        value: "${CLUB_KEY}",
        sent_to: ["url"],
      }),
    ],
  });
  const again =
    "Enter the access token again: the stored one was given for https://old.example.com.";
  // Its address is marked up, so the sentence is read across the marks.
  const said = () => screen.getByRole("form").textContent;
  const address = screen.getByLabelText(/^Address/);
  expect(said()).not.toContain(again);
  fireEvent.change(address, { target: { value: "https://new.example.com" } });
  expect(said()).toContain(again);
  expect(screen.getByText("Engineer then signs in there too.")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  await screen.findByText("One answer is not filled in yet.");
  expect(wrote).not.toHaveBeenCalled();
  fireEvent.change(address, { target: { value: "https://old.example.com" } });
  expect(said()).not.toContain(again);
  expect(screen.queryByText("Engineer then signs in there too.")).toBeNull();
});

// A TAB CLOSED OVER WHAT WAS TYPED asks first, and what a save took is nobody's to lose.
// Mutation: hold what the form opened with for as long as it is open.
test("a form asks before it goes away until what was typed is saved", async () => {
  vi.stubGlobal("fetch", async () => engineJson({}, 200));
  form({
    ...acmeClub({ connected: true }),
    configured: true,
    requirements: [
      req({ field: "url", label: "Address", kind: "url", value: "https://old.example.com" }),
    ],
  });
  const asks = () => !window.dispatchEvent(new Event("beforeunload", { cancelable: true }));
  expect(asks()).toBe(false);
  const address = screen.getByLabelText(/^Address/);
  fireEvent.change(address, { target: { value: "https://old.example.com/desk" } });
  expect(asks()).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  await waitFor(() => expect(asks()).toBe(false));
});
