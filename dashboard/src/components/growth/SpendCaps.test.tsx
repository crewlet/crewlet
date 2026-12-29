/**
 * The caps an admin sets are what the document stores: both or neither per
 * account, in the account's currency, checked by the engine before they are
 * saved, and never offered to a reader who may not write the document.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { Router } from "~/app/router.tsx";
import { SessionReading } from "~/lib/frameSession.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { afterMicrotasks, settled } from "~/test/settle.ts";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import type { GrowthSpend } from "~/contract/growth.ts";
import type { CapAccount } from "./caps.ts";
import { SpendCaps, SpendCapsSection } from "./SpendCaps.tsx";
import type { CapWords } from "./words.ts";

const save = vi.hoisted(() => vi.fn());
const read = vi.hoisted(() => vi.fn());
const check = vi.hoisted(() => vi.fn());
vi.mock("~/protocol/configWrite.ts", async (original) => ({
  ...(await original<typeof import("~/protocol/configWrite.ts")>()),
  getConfig: read,
  savePatch: save,
  dryRunPatch: check,
}));

const access = vi.hoisted(() => vi.fn());
vi.mock("~/lib/useWriteAccess.ts", async (original) => ({
  ...(await original<typeof import("~/lib/useWriteAccess.ts")>()),
  useConfigWriteAccess: access,
}));

const SPEND: GrowthSpend = {
  accounts: [{ account: "123-456-7890", currency: "EUR", per_change: "50.00", daily: "200.00" }],
};
const ACCOUNTS = [
  { id: "123-456-7890", name: "Nimbus Ads", currency: "EUR" },
  { id: "987-654-3210", name: "Nimbus Japan", currency: "JPY" },
];

/** `node` inside the frame a growth tab draws in, read by an admin. */
function framed(node: ReactNode) {
  const store = new Store();
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = () =>
    Promise.resolve(ADMIN_VIEWER);
  return render(
    <ClientContext.Provider value={{ store, socket }}>
      <SessionReading>
        <ViewerProvider>
          <Router>{node}</Router>
        </ViewerProvider>
      </SessionReading>
    </ClientContext.Provider>,
  );
}

const ACME: CapWords = {
  product: "Acme Ads",
  note: "",
  account: { label: "Account ID" },
};

async function mount(
  spend: GrowthSpend = SPEND,
  accounts: CapAccount[] = ACCOUNTS,
  onSaved = () => {},
) {
  const view = framed(
    <SpendCaps kind="acme_ads" words={ACME} spend={spend} accounts={accounts} onSaved={onSaved} />,
  );
  await settled();
  return view;
}

beforeEach(() => {
  vi.clearAllMocks();
  access.mockReturnValue({ can: true });
  read.mockResolvedValue({
    kind: "document",
    document: { integrations: { acme_ads: { enabled: true, spend: SPEND } } },
    etag: '"rev"',
  });
  check.mockResolvedValue({ kind: "valid", warnings: [], derived: null });
  save.mockResolvedValue({ kind: "saved", revisionId: "r", epoch: 2, warnings: [], derived: null });
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

// THE SECTION'S READ IS THE TAB'S OWN, made as it opens: one the engine
// refused naming a wait is made again once that ends ([readConfig]), never
// said as settings that could not be read. Mutation: read the document once,
// as a press does, and the section says its caps could not be read.
test("the section reads the document again after the wait the engine named", async () => {
  const actual = await vi.importActual<typeof import("~/protocol/configWrite.ts")>(
    "~/protocol/configWrite.ts",
  );
  read.mockImplementation(actual.getConfig);
  let refuse = true;
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL) => {
      if (new URL(String(input), location.href).pathname !== "/config") {
        return new Promise<Response>(() => {});
      }
      if (!refuse) {
        return Promise.resolve(
          engineJson({ integrations: { acme_ads: { enabled: true, spend: SPEND } } }, 200, {
            ETag: '"rev"',
          }),
        );
      }
      refuse = false;
      return Promise.resolve(
        engineJson({ error: "unavailable", detail: "catching up" }, 503, { "Retry-After": "2" }),
      );
    }),
  );
  vi.useFakeTimers();
  framed(<SpendCapsSection kind="acme_ads" words={ACME} accounts={ACCOUNTS} />);
  await afterMicrotasks();
  expect(screen.getByText("Reading the caps.")).toBeTruthy();
  await act(() => vi.advanceTimersByTimeAsync(2_000));
  await afterMicrotasks();
  expect(screen.getByText("€50.00")).toBeTruthy();
});

test("each account's caps are drawn in its own currency, and an account without caps is said", async () => {
  await mount();
  expect(screen.getByText("€50.00")).toBeTruthy();
  expect(screen.getByText("€200.00")).toBeTruthy();
  expect(
    screen.getByText("Nimbus Japan has no caps, so agents cannot ask to spend on it."),
  ).toBeTruthy();
});

test("a raise is checked by the engine, then saved as the document stores it", async () => {
  await mount();
  fireEvent.click(screen.getByRole("button", { name: "Set spending caps" }));
  const dialog = await screen.findByRole("dialog");
  expect(dialog.textContent).toContain(
    "Raising a cap asks you to confirm it’s you unless you did recently.",
  );
  fireEvent.change(within(dialog).getAllByRole("textbox", { name: /Daily/ })[0]!, {
    target: { value: "250" },
  });
  fireEvent.click(within(dialog).getByRole("button", { name: "Save caps" }));
  await waitFor(() => expect(save).toHaveBeenCalled());
  expect(check).toHaveBeenCalled();
  const [patch, etag, summary] = save.mock.calls[0]!;
  expect(patch).toEqual({
    integrations: {
      acme_ads: {
        spend: {
          accounts: [
            { account: "123-456-7890", currency: "EUR", per_change: "50.00", daily: "250.00" },
          ],
        },
      },
    },
  });
  expect(etag).toBe('"rev"');
  expect(summary).toBe("Set the spending caps of Acme Ads");
});

test("a new account takes its currency from the vendor, and half a pair cannot be saved", async () => {
  await mount();
  fireEvent.click(screen.getByRole("button", { name: "Set spending caps" }));
  const dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "Nimbus Japan" }));
  // An account the vendor reports keeps its ID and currency: neither is asked.
  expect(within(dialog).queryByRole("textbox", { name: "Account ID" })).toBeNull();
  const per = within(dialog).getAllByRole("textbox", { name: /Per change/ })[1]!;
  expect(per.getAttribute("placeholder")).toBe("0");
  fireEvent.change(per, { target: { value: "3400" } });
  expect(await within(dialog).findByText(/Set both caps, or neither/)).toBeTruthy();
  fireEvent.click(within(dialog).getByRole("button", { name: "Save caps" }));
  expect(save).not.toHaveBeenCalled();
});

test("a reader who may not write the document is told why, and opens no form", async () => {
  access.mockReturnValue({
    can: false,
    block: "refused",
    reason: "Only an admin changes the company's settings.",
  });
  await mount();
  const button = screen.getByRole("button", { name: "Set spending caps" });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(button);
  expect(screen.queryByRole("dialog")).toBeNull();
});

const documentOf = (spend: GrowthSpend) => ({
  kind: "document",
  document: { integrations: { acme_ads: { enabled: true, spend } } },
  etag: '"rev"',
});

test("a stored row without its currency is put right in place, and saved", async () => {
  const bare: GrowthSpend = {
    accounts: [{ account: "123-456-7890", per_change: "50", daily: "200" }],
  };
  read.mockResolvedValue(documentOf(bare));
  await mount(bare);
  fireEvent.click(screen.getByRole("button", { name: "Set spending caps" }));
  const dialog = await screen.findByRole("dialog");
  expect(within(dialog).queryByRole("textbox", { name: "Account ID" })).toBeNull();
  const currency = within(dialog).getByRole("textbox", { name: "Currency" });
  expect(within(dialog).getByText(/three-letter code/)).toBeTruthy();
  fireEvent.change(currency, { target: { value: "eur" } });
  await waitFor(() => expect(within(dialog).queryByText(/three-letter code/)).toBeNull());
  fireEvent.click(within(dialog).getByRole("button", { name: "Save caps" }));
  await waitFor(() => expect(save).toHaveBeenCalled());
  expect(save.mock.calls[0]![0]).toEqual({
    integrations: {
      acme_ads: {
        spend: {
          accounts: [
            { account: "123-456-7890", currency: "EUR", per_change: "50.00", daily: "200.00" },
          ],
        },
      },
    },
  });
});

test("an account the vendor gives no name is told by its ID everywhere", async () => {
  await mount(SPEND, [...ACCOUNTS, { id: "555-000-1111", name: "", currency: "USD" }]);
  expect(screen.getByText(/^2 accounts have no caps/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Set spending caps" }));
  const dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "555-000-1111" }));
  expect(within(dialog).getByRole("heading", { name: "555-000-1111" })).toBeTruthy();
  expect(
    within(dialog).getByRole("button", { name: "Remove the caps of 555-000-1111" }),
  ).toBeTruthy();
});

test("caps another admin saved since the form opened are reloaded, never written over", async () => {
  const onSaved = vi.fn();
  await mount(SPEND, ACCOUNTS, onSaved);
  read.mockResolvedValue(
    documentOf({
      accounts: [
        ...SPEND.accounts!,
        { account: "987-654-3210", currency: "JPY", per_change: "500", daily: "2000" },
      ],
    }),
  );
  fireEvent.click(screen.getByRole("button", { name: "Set spending caps" }));
  const dialog = await screen.findByRole("dialog");
  fireEvent.change(within(dialog).getAllByRole("textbox", { name: /Daily/ })[0]!, {
    target: { value: "250" },
  });
  fireEvent.click(within(dialog).getByRole("button", { name: "Save caps" }));
  expect(await within(dialog).findByText(/Reload to see the caps as they are now/)).toBeTruthy();
  expect(save).not.toHaveBeenCalled();
  // Reload hands back to the section, which reads the caps again, so the next save is made
  // over what is there now.
  fireEvent.click(within(dialog).getByRole("button", { name: /Reload/ }));
  await waitFor(() => expect(onSaved).toHaveBeenCalledTimes(1));
});

test("caps the account's currency does not match, or with no currency, are flagged as refusing spend", async () => {
  await mount({
    accounts: [
      { account: "123-456-7890", currency: "USD", per_change: "50", daily: "200" },
      { account: "987-654-3210", per_change: "500", daily: "2000" },
    ],
  });
  expect(screen.getByText("The account is in EUR: spending refused")).toBeTruthy();
  expect(screen.getByText("No currency: spending refused")).toBeTruthy();
  // A cap that cannot be drawn as money is never drawn as a bare number.
  expect(screen.queryByText("500")).toBeNull();
  expect(screen.getAllByText(/not readable as an amount/)).toHaveLength(2);
});

const DESK_ADS = {
  product: "Acme Desk (desk_eu)",
  note: "Acme Desk may spend more than a daily budget on a single day.",
  account: {
    label: "Ad account",
    hint: [{ text: "The number after " }, { ui: ["act_"] }],
    example: "act_1234567890",
  },
};

// AN INSTALLED APP'S CAPS ARE SAID IN ITS WORDS and stored under its connection, whatever that
// is called. Mutation: name the product by its kind, or the account "Account ID", and this is red.
test("an installed app's caps are drawn in its own words and saved under its connection", async () => {
  read.mockResolvedValue({
    kind: "document",
    document: { integrations: { desk_eu: { module: "desk" } } },
    etag: '"rev"',
  });
  framed(
    <SpendCaps
      kind="desk_eu"
      words={DESK_ADS}
      spend={{}}
      accounts={[]}
      unlisted="Acme Desk did not list its accounts just now."
      onSaved={() => {}}
    />,
  );
  await settled();
  expect(
    screen.getByText(
      "No account has spending caps, so agents cannot ask to spend on Acme Desk (desk_eu).",
    ),
  ).toBeTruthy();
  expect(screen.getByText(/^Caps limit the budgets agents may set\. Acme Desk may/)).toBeTruthy();
  expect(
    screen.getByText(
      "Acme Desk did not list its accounts just now. You can still type an account.",
    ),
  ).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Set spending caps" }));
  const dialog = await screen.findByRole("dialog", {
    name: "Spending caps for Acme Desk (desk_eu)",
  });
  fireEvent.click(within(dialog).getByRole("button", { name: "Another account" }));
  const account = within(dialog).getByRole("textbox", { name: "Ad account" });
  expect(account.getAttribute("placeholder")).toBe("act_1234567890");
  expect(dialog.textContent).toContain("The number after act_");
  const type = (name: RegExp | string, value: string) =>
    fireEvent.change(within(dialog).getByRole("textbox", { name }), { target: { value } });
  type("Ad account", "act_7");
  type("Currency", "eur");
  type(/Per change/, "50");
  type(/Daily/, "500");
  fireEvent.click(within(dialog).getByRole("button", { name: "Save caps" }));
  await waitFor(() => expect(save).toHaveBeenCalled());
  const [patch, , summary] = save.mock.calls[0]!;
  expect(patch).toEqual({
    integrations: {
      desk_eu: {
        spend: {
          accounts: [{ account: "act_7", currency: "EUR", per_change: "50.00", daily: "500.00" }],
        },
      },
    },
  });
  expect(summary).toBe("Set the spending caps of Acme Desk (desk_eu)");
});

// AN AGENCY HAS HUNDREDS OF ACCOUNTS, which are found by name or ID and not a button each.
// Mutation: draw a button for every account, or leave the ID out of the search, and this is red.
test("many accounts are searched, and each one found gets its row", async () => {
  const many = Array.from({ length: 40 }, (_, n) => ({
    id: `act_${n}`,
    name: n === 39 ? "" : `Client ${n}`,
    currency: "EUR",
  }));
  await mount({}, many);
  fireEvent.click(screen.getByRole("button", { name: "Set spending caps" }));
  const dialog = await screen.findByRole("dialog");
  expect(within(dialog).queryByRole("button", { name: "Client 7" })).toBeNull();
  const find = within(dialog).getByRole("combobox", { name: "Find an account" });
  const options = () =>
    within(dialog)
      .queryAllByRole("option")
      .map((o) => o.textContent);
  expect(options()).toHaveLength(40);
  fireEvent.change(find, { target: { value: "client 38" } });
  expect(options()).toEqual([expect.stringContaining("Client 38")]);
  fireEvent.click(within(dialog).getByRole("option"));
  expect(within(dialog).getByRole("heading", { name: "Client 38 (act_38)" })).toBeTruthy();

  fireEvent.change(find, { target: { value: "ACT_39" } });
  fireEvent.click(within(dialog).getByRole("option"));
  expect(within(dialog).getByRole("heading", { name: "act_39" })).toBeTruthy();
  // WHAT HAS A ROW IS NOT FOUND AGAIN, and what nobody has is said.
  fireEvent.change(find, { target: { value: "act_39" } });
  expect(options()).toEqual([]);
  expect(dialog.textContent).toContain("No account matches “act_39”.");
});
