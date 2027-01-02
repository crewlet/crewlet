// THE HUB, A MODULE'S PAGE AND THE INSTALL QUESTION, LAID OUT on a wide
// screen, a tablet and a phone in light and dark: nothing runs out sideways,
// whatever long words a stranger's module brings.
import { cleanup, fireEvent, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import type { ModuleAsks, ModuleCategory, CatalogModule } from "~/contract/modules.ts";
import { useRoute } from "~/app/router.tsx";
import { overflowing } from "~/test/layout.tsx";
import { engineAnswer, mountSettings, stubEngine } from "~/test/settingsScreen.tsx";
import { eventually } from "~/test/settle.ts";
import { Integrations } from "../Directory.tsx";

const LOGO =
  '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect width="24" height="24" rx="6" fill="#635bff"/></svg>';

const ASKS: ModuleAsks = {
  hosts: ["api.payments.example.com", "<Workspace>.a-rather-long-name-of-a-host.example.com"],
  links: ["dash.payments.example.com"],
  secrets: [
    { name: "key", label: "Secret key", agents: false, optional: false },
    { name: "token", label: "Restricted key", agents: true, optional: true },
  ],
  people: { label: "Payments member ID", hint: [], mention: "<@{id}>" },
  box: ["PAYMENTS_KEY", "PAYMENTS_A_VERY_LONG_NAME_OF_A_VARIABLE_THAT_DOES_NOT_WRAP_BY_ITSELF"],
  git: ["git.a-rather-long-name-of-a-host-with-repositories.example.com"],
  events: [
    { did: "A payment failed", told: ["Find out why, and tell its owner."], wakes: ["a"] },
    { did: "A dispute was opened", told: ["Gather what answers it."], wakes: ["b"] },
  ],
  tools: [
    {
      name: "refund_payment",
      about: "Give a payment back.",
      writes: true,
      asks: "each",
      from: "Read and refund",
    },
    { name: "find_customer", about: "Look a customer up.", writes: false, asks: "", from: "" },
  ],
  checks: [{ name: "payout", about: "Where a payout has got to.", said: "It is {state}." }],
  atlas: [{ name: "domains", label: "Checkout domains", as: "payments" }],
  owns: ["domain"],
  servers: ["payments-docs"],
  program: true,
  accounts: true,
  accounts_chosen: true,
  permissions: [
    { name: "contents", label: "Contents" },
    { name: "pull_requests", label: "Pull requests" },
  ],
  ends: true,
  runs: [
    { name: "anchor", label: "Setup script for the account agents work in", text: false },
    { name: "key", label: "Public key of the account agents work in", text: true },
  ],
  trips: [{ name: "install", label: "Approve the app for a whole workspace at Payments" }],
  sign_in: {
    label: "Sign in with Payments",
    hint: [],
    scopes: ["https://www.example.com/auth/payments.accounts.readonly", "payments.write"],
    optional: true,
  },
  spend: {
    label: "Billing account",
    hint: [],
    example: "",
    note: "Payments may take a little more than a daily budget on a single day, and never more than thirty of them in a month.",
  },
  jobs: ["chat", "chat_thread", "code_host"],
  products: [
    {
      name: "payments_tax",
      title: "Payments Tax",
      summary: "What is owed where",
      category: "payments",
      asks: {
        hosts: ["tax.a-rather-long-name-of-a-host.example.com"],
        links: [],
        secrets: [{ name: "token", label: "Tax token", agents: true, optional: false }],
        people: null,
        box: [],
        git: [],
        events: [],
        tools: [{ name: "rate", about: "Look a rate up.", writes: false, asks: "", from: "" }],
        checks: [],
        atlas: [],
        owns: [],
        servers: [],
        program: false,
        accounts: false,
        accounts_chosen: false,
        permissions: [],
        ends: false,
        runs: [],
        trips: [],
        sign_in: null,
        spend: null,
        jobs: [],
        products: [],
      },
    },
  ],
};

const listed = (
  name: string,
  title: string,
  category: ModuleCategory,
  summary: string,
): CatalogModule => ({
  name,
  title,
  summary,
  category,
  publisher: "example",
  products: [],
  logo: `sha256:${"b".repeat(64)}`,
  newest: {
    version: "2.1.0",
    source: `registry.example.com/a-publisher-with-a-long-name/crewlet-${name}`,
    digest: `sha256:${"a".repeat(64)}`,
    published: "2026-12-14T00:00:00Z",
    format: 1,
  },
});

/** What the Hub has of one module beside its tile. */
const beside = ({ title, summary }: CatalogModule) => ({
  readme: `# ${title}\n\n${summary}.\n\n## Set it up\n\n1. Create a key.\n2. Paste it here.\n\n\`\`\`\nhttps://registry.example.com/a/very/long/address/that/no/phone/shows/on/one/line/of/its/screen\n\`\`\``,
  licence: "MIT",
  asks: ASKS,
});

const SHELF = [
  listed("payments", "Example Payments", "payments", "Payments, invoices and disputes"),
  listed("crm", "Example CRM", "sales", "Deals, contacts and the notes agents leave on them"),
  listed("desk", "Example Desk", "support", "Tickets that wake the agent they are for"),
];

function Routed() {
  const { path } = useRoute();
  return <Integrations kind={path[2]} module={path[3]} />;
}

function open(hash: string, looked?: Response) {
  stubEngine((call) => {
    const [path] = call.path.split("?");
    const m = SHELF[0]!;
    if (path === "/modules/look" && looked) return looked.clone();
    if (path === "/modules/look") {
      const offered = { ...m, ...m.newest!, ...beside(m), logo: LOGO, connections: [] };
      return engineAnswer(
        {
          module: offered,
          publisher: "",
          installed: null,
          new: ASKS,
          reworded: [],
          stale: [],
          needed: [],
        },
        200,
      );
    }
    if (path === "/modules") return engineAnswer({ modules: [] }, 200);
    if (path === "/modules/catalog") {
      return engineAnswer(
        { off: false, problem: "", read_at: "2026-12-26T09:00:00Z", modules: SHELF },
        200,
      );
    }
    if (path?.endsWith("/logo")) return engineAnswer({ digest: m.logo, logo: LOGO }, 200);
    const opened = SHELF.find((one) => path === `/modules/catalog/${one.name}`);
    if (opened) return engineAnswer({ ...opened, ...beside(opened) }, 200);
    if (path === "/setup/integrations") return engineAnswer({ tools: [], external_url: null }, 200);
    if (path === "/config" && call.method === "PATCH") {
      return engineAnswer({ error: "invalid_config", detail: "Payments is a name it has." }, 400);
    }
    if (path === "/config") return engineAnswer({ name: "Example" }, 200, { ETag: '"r1"' });
    return engineAnswer({}, 200);
  });
  mountSettings(
    <Routed />,
    {
      integrations: { integrations: [], tools: [], traffic_known: true, traffic_since: null },
      fleet: { nodes: [] },
    },
    { hash },
  );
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
  open("#/company/integrations/catalog");
  fireEvent.click(await screen.findByRole("link", { name: "Example Payments" }));
  await screen.findByText("Set it up");
  expect(overflowing(document.body)).toEqual([]);
  location.hash = "#/company/integrations/catalog";
  await screen.findByRole("searchbox");
  expect(overflowing(document.body)).toEqual([]);
  location.hash = "#/company/integrations/catalog/payments";
  fireEvent.click(await screen.findByRole("button", { name: "Install" }));
  await screen.findByText("Install Example Payments?");
  expect(overflowing(document.body)).toEqual([]);
});

// A REFUSAL REPEATS THE ADDRESS, which is one long word. Mutation: let it run on as it
// stands and it leaves the dialog on the right.
test.each([1440, 390])("at %ipx a refused address breaks inside the dialog", async (width) => {
  await page.viewport(width, 1000);
  const address = `registry.example.com/a-publisher/crewlet-payments:2.1.0@sha256:${"a".repeat(63)}`;
  const detail = `"${address}" must have sha256: and 64 hex digits after the @, or end before it`;
  open("#/company/integrations/catalog", engineAnswer({ error: "module_unusable", detail }, 422));
  fireEvent.click(await screen.findByRole("button", { name: "Add one from an address or a file" }));
  const dialog = await screen.findByRole("dialog");
  fireEvent.change(within(dialog).getByLabelText("Address"), { target: { value: address } });
  fireEvent.click(within(dialog).getByRole("button", { name: "Look it up" }));
  const refusal = await within(dialog).findByText(/64 hex digits/);
  expect(refusal.scrollWidth).toBeLessThanOrEqual(refusal.clientWidth + 1);
  expect(refusal.getBoundingClientRect().right).toBeLessThan(dialog.getBoundingClientRect().right);
});

// WHAT IS AGREED TO IS SEEN AT ONCE, whatever a module asks for: this one has every kind
// of thing there is. Mutation: draw each line's rest open and this is red.
test("the whole question is about a screen long", async () => {
  await page.viewport(1440, 900);
  open("#/company/integrations/catalog/payments");
  fireEvent.click(await screen.findByRole("button", { name: "Install" }));
  await screen.findByText("Install Example Payments?");
  const body = document.querySelector(".crewlet-modal__body")!;
  expect(body.scrollHeight).toBeLessThan(1000);
});

// A PRESS ANSWERED OUT OF SIGHT is one made again. Mutation: draw the outcome at the
// end of the body and it is below the window.
test.each([1440, 390])("at %ipx a refused install is in view without scrolling", async (width) => {
  await page.viewport(width, 500);
  open("#/company/integrations/catalog/payments");
  fireEvent.click(await screen.findByRole("button", { name: "Install" }));
  await screen.findByText("Install Example Payments?");
  const dialog = screen.getByRole("dialog");
  const body = dialog.querySelector(".crewlet-modal__body")!;
  const foot = dialog.querySelector(".crewlet-modal__footer")!;
  const install = within(foot as HTMLElement).getByRole("button", { name: "Install" });
  // Whoever presses a button is at it. From a field that the answer covers, the body goes there.
  install.focus();
  fireEvent.click(install);
  const refusal = (await screen.findByText("Nothing was saved")).getBoundingClientRect();
  expect(body.scrollTop).toBe(0);
  expect(body.scrollHeight).toBeGreaterThan(body.clientHeight);
  expect(refusal.top).toBeGreaterThan(body.getBoundingClientRect().top);
  expect(refusal.bottom).toBeLessThanOrEqual(foot.getBoundingClientRect().top);

  // It stands on the foot, and at the end of the question hides none of it.
  const outcome = dialog.querySelector(".modal-outcome")!;
  const asks = dialog.querySelector(".int-asks")!;
  body.scrollTop = body.scrollHeight;
  await eventually(() =>
    expect(outcome.getBoundingClientRect().top).toBeGreaterThanOrEqual(
      asks.getBoundingClientRect().bottom,
    ),
  );
  const gap = foot.getBoundingClientRect().top - outcome.getBoundingClientRect().bottom;
  expect(Math.abs(gap)).toBeLessThanOrEqual(1);
});
