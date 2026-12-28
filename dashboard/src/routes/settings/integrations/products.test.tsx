/**
 * The products of a module nobody here has heard of, followed as an administrator follows
 * them: from the connection they rest on to each one's own form and page, and back.
 */

import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { useRoute } from "~/app/router.tsx";
import {
  engineAnswer,
  mountSettings,
  stubEngine,
  type EngineCall,
} from "~/test/settingsScreen.tsx";
import type { SetupToolState } from "~/protocol/index.ts";
import { Integrations } from "./Directory.tsx";
import { DESK, SUITE, connectedAs, deskAccess, deskSetup, suiteSetup } from "./moduleFixtures.ts";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "";
});

function Routed() {
  const { path } = useRoute();
  return <Integrations kind={path[2]} module={path[3]} />;
}

/** The product as the engine lists it before anybody connected it, `base` set up. */
function offer(base: string): SetupToolState {
  const first = {
    id: "base",
    title: "Set up Acme Suite first",
    where: "Crewlet",
    text: [{ text: "Acme Mail works with what Acme Suite is set up with." }],
    needs: base,
    needs_name: "Acme Suite",
    connected: true,
    done: true,
  };
  return { ...suiteSetup("suite_mail", base, false), prepare: [first] };
}

/** Opens `hash` with a connection under each key of `connected`, which says what it rests on. */
async function open(
  hash: string,
  connected: Readonly<Record<string, string>>,
  { unfinished = [], offered = false }: { unfinished?: readonly string[]; offered?: boolean } = {},
): Promise<EngineCall[]> {
  const keys = Object.keys(connected);
  const calls = stubEngine((call) => {
    const [path, query] = call.path.split("?");
    if (path === "/modules") {
      const modules = [{ ...SUITE, connections: keys }, DESK];
      return engineAnswer({ modules }, 200);
    }
    if (path === "/setup/integrations") {
      const tools = keys.map((key) => ({
        ...suiteSetup(key, connected[key]!, true),
        ...(unfinished.includes(key) ? { satisfied: false, form_complete: false } : {}),
      }));
      const others = [deskSetup("desk", false), ...(offered ? [offer(keys[0]!)] : [])];
      return engineAnswer({ tools: [...tools, ...others], external_url: null }, 200);
    }
    if (path?.endsWith("/access")) return engineAnswer(deskAccess("suite", {}), 200);
    if (path?.endsWith("/inputs")) return engineAnswer({ revision_id: "r2" }, 200);
    const name = path?.split("/").pop() ?? "";
    if (call.path.startsWith("/setup/integrations/") && query) {
      return engineAnswer(
        suiteSetup(name, new URLSearchParams(query).get("base") ?? "", false),
        200,
      );
    }
    return engineAnswer({}, 200);
  });
  const rows = connectedAs(keys, (key) =>
    connected[key]
      ? { module: "suite", product: "suite_mail", title: "Acme Mail" }
      : { module: "suite", title: "Acme Suite" },
  );
  mountSettings(<Routed />, { integrations: rows }, { hash });
  await act(async () => {});
  return calls;
}

const PAGE = "#/company/integrations/";
const PRODUCTS = `${PAGE}suite?tab=products`;

/** The products' list, on the tab of that name. */
async function listed(): Promise<HTMLElement> {
  const section = (await screen.findByRole("heading", { name: "Products" })).closest("section")!;
  return within(section).getByRole("list");
}

/** The sentence a held button is described by. */
function heldReason(button: HTMLElement): string {
  return (button.getAttribute("aria-describedby") ?? "")
    .split(/\s+/)
    .map((id) => document.getElementById(id)?.textContent ?? "")
    .join(" ");
}

// IT SAYS BOTH ON EVERY REQUEST, since the connection is there for nobody before its save.
// Mutation: leave the product out of the address, and the engine is asked for another form.
test("a product is connected from the page of the connection it rests on", async () => {
  const calls = await open(PRODUCTS, { suite: "" });
  const line = within(await listed()).getByRole("listitem");
  expect(line.textContent).toContain("Mail nobody sends.");
  expect(within(line).queryByRole("link")).toBeNull();
  fireEvent.click(within(line).getByRole("button", { name: "Connect Acme Mail" }));
  await waitFor(() =>
    expect(location.hash).toBe(`${PAGE}suite_mail?base=suite&product=suite_mail&edit=settings`),
  );
  expect(await screen.findByRole("heading", { name: "Acme Mail" })).toBeTruthy();
  fireEvent.click(await screen.findByRole("button", { name: "Connect" }));
  await waitFor(() => {
    const saved = calls.find((c) => c.path.includes("/inputs"));
    expect(saved?.path).toBe("/setup/integrations/suite_mail/inputs?base=suite&product=suite_mail");
    expect(saved?.body).toMatchObject({
      values: { "connection.base": "suite", "connection.product": "suite_mail" },
    });
  });
  await waitFor(() =>
    expect(location.hash).toBe(`${PAGE}suite_mail?base=suite&product=suite_mail&tab=settings`),
  );
});

// ASK CREWLET'S LINKS SAY ITS NAME ALONE, which is enough: the engine lists it with what it
// rests on. Mutation: ask for another name because the list has this one.
test("a product nobody connected has its form under its name alone", async () => {
  const calls = await open(`${PAGE}suite_mail?edit=settings`, { suite: "" }, { offered: true });
  expect(await screen.findByRole("heading", { name: "Acme Mail" })).toBeTruthy();
  // WHAT IT RESTS ON IS SET UP, so nothing is left to say of it.
  expect(screen.queryByText(/Set up Acme Suite first/)).toBeNull();
  fireEvent.click(await screen.findByRole("button", { name: "Connect" }));
  await waitFor(() =>
    expect(calls.find((c) => c.path.includes("/inputs"))?.body).toMatchObject({
      values: { "connection.base": "suite", "connection.product": "suite_mail" },
    }),
  );
});

test("one the engine lists is connected under its own name, and no other is asked for", async () => {
  await open(PRODUCTS, { suite: "" }, { offered: true });
  const line = within(await listed()).getByRole("listitem");
  fireEvent.click(within(line).getByRole("button", { name: "Connect Acme Mail" }));
  await waitFor(() => expect(location.hash).toContain(`${PAGE}suite_mail?base=suite`));
  expect(screen.queryByRole("dialog")).toBeNull();
});

test("a form that is put away leads back to the products", async () => {
  await open(`${PAGE}suite_mail?base=suite&product=suite_mail&edit=settings`, { suite: "" });
  fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));
  await waitFor(() => expect(location.hash).toBe(PRODUCTS));
  expect(await listed()).toBeTruthy();
});

// THE NAME IS TAKEN BY THE FIRST ACCOUNT'S, so a person is asked for another.
test("a second account's product asks for a name", async () => {
  await open(`${PAGE}suite_eu?tab=products`, { suite: "", suite_eu: "", suite_mail: "suite" });
  fireEvent.click(within(await listed()).getByRole("button", { name: "Connect Acme Mail" }));
  const asked = await screen.findByRole("dialog", { name: "Connect Acme Mail" });
  const name = within(asked).getByRole("textbox", { name: "Name" });
  expect(name.getAttribute("placeholder")).toBe("suite_mail_2");
  fireEvent.change(name, { target: { value: "mail_eu" } });
  fireEvent.click(within(asked).getByRole("button", { name: "Continue" }));
  await waitFor(() =>
    expect(location.hash).toBe(`${PAGE}mail_eu?base=suite_eu&product=suite_mail&edit=settings`),
  );
});

test("one that is connected is the way to its page, and holds what it rests on", async () => {
  await open(PRODUCTS, { suite: "", suite_eu: "", suite_mail: "suite" });
  const line = within(await listed()).getByRole("listitem");
  const link = within(line).getByRole("link", { name: "Acme Mail" });
  expect(link.getAttribute("href")).toBe(`${PAGE}suite_mail`);
  expect(line.textContent).toContain("Connected");
  expect(within(line).queryByRole("button")).toBeNull();
  const drop = screen.getByRole("button", { name: "Disconnect" });
  expect(drop.getAttribute("aria-disabled")).toBe("true");
  expect(heldReason(drop)).toContain("Disconnect Acme Mail first.");
  fireEvent.click(drop);
  expect(screen.queryByRole("alertdialog")).toBeNull();
  cleanup();

  // NOTHING RESTS ON THE OTHER ACCOUNT, which goes when a person says so.
  await open(`${PAGE}suite_eu`, { suite: "", suite_eu: "", suite_mail: "suite" });
  fireEvent.click(await screen.findByRole("button", { name: "Disconnect" }));
  expect(await screen.findByRole("alertdialog")).toBeTruthy();
});

test("a product's page names its connection, and has neither products nor a second account", async () => {
  await open(`${PAGE}suite_mail?tab=products`, { suite: "", suite_mail: "suite" });
  const base = await screen.findByRole("link", { name: "Acme Suite" });
  expect(base.getAttribute("href")).toBe(PRODUCTS);
  const tabs = screen.getAllByRole("tab").map((tab) => tab.textContent);
  expect(tabs).toEqual(["Agents0", "Activity", "Settings"]);
  expect(screen.queryByRole("button", { name: "Connect another" })).toBeNull();
  expect(screen.getByRole("button", { name: "Disconnect" }).getAttribute("aria-disabled")).not.toBe(
    "true",
  );
});

// A PRODUCT WORKS WITH WHAT ITS MODULE IS SET UP WITH, so that comes first.
test("nothing is connected at a module that is not set up yet", async () => {
  await open(PRODUCTS, { suite: "" }, { unfinished: ["suite"] });
  const connect = within(await listed()).getByRole("button", { name: "Connect Acme Mail" });
  expect(connect.getAttribute("aria-disabled")).toBe("true");
  expect(heldReason(connect)).toContain("Finish setting up Acme Suite first.");
  fireEvent.click(connect);
  expect(location.hash).toBe(PRODUCTS);
});
