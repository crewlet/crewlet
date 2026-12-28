/**
 * An agent's identity at the vendor, on the one pattern: its box acts as the
 * engine says it may, and its sheet is the engine's guide.
 */

import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { LayerHost } from "@crewlethq/ui";
import type { AccessIdentity, AccessSeat } from "~/contract/access.ts";
import { IdentityBox, IdentitySheet, verdictOf } from "./Identity.tsx";
import { identityRequest } from "~/lib/seatAccess/identitySave.ts";
import { metaAdsIdentityAnswer } from "./fixtures.ts";

afterEach(cleanup);

const SEAT: AccessSeat = metaAdsIdentityAnswer("company").seats[0]!;

/** Growth's identity at Meta in a state, as the engine words it. */
const atMeta = (state: Parameters<typeof metaAdsIdentityAnswer>[0]): AccessIdentity =>
  metaAdsIdentityAnswer(state).seats[0]!.lanes.meta_ads!.identity!;

/** Growth on the company's system user, its own not set up. */
const COMPANYS = atMeta("company");

function sheetOf(identity: AccessIdentity, onCheck = vi.fn()) {
  render(
    <LayerHost>
      <IdentitySheet
        seat={SEAT}
        identity={identity}
        guide={identity.guide!}
        onClose={vi.fn()}
        onCheck={onCheck}
      />
    </LayerHost>,
  );
  return screen.getByRole("dialog");
}

function boxOf(identity: AccessIdentity, onSetUp = vi.fn()) {
  render(
    <LayerHost>
      <IdentityBox
        seat={SEAT}
        vendor="Meta"
        identity={identity}
        checking={false}
        held={undefined}
        onSetUp={onSetUp}
        onUseCompany={vi.fn()}
      />
    </LayerHost>,
  );
}

// AN IDENTITY IS REPLACED ONLY WHERE THE AGENT HAS ONE OF ITS OWN: before that
// its box and its sheet say Set up, with the name to copy.
//
// Mutation: title every sheet Replace identity, and the first case fails.
test("an identity is set up until the agent has its own, then replaced", () => {
  const onSetUp = vi.fn();
  boxOf(COMPANYS, onSetUp);
  fireEvent.click(screen.getByRole("button", { name: "Set up identity: Growth" }));
  expect(onSetUp).toHaveBeenCalledOnce();
  expect(screen.getByText(COMPANYS.said)).toBeTruthy();
  cleanup();

  const setUp = sheetOf(COMPANYS);
  expect(within(setUp).getByText(/Set up identity: Growth/)).toBeTruthy();
  expect(within(setUp).queryByText(/Replace identity/)).toBeNull();
  expect(within(setUp).getAllByText("crewlet-growth").length).toBeGreaterThan(0);
  // The steps by hand are folded under Make it for me, so read the list as written.
  const items = [...setUp.querySelectorAll("li")].map((li) => li.textContent);
  expect(items).toContain("Press Add.");
  cleanup();

  expect(within(sheetOf(atMeta("ready"))).getByText(/Replace identity: Growth/)).toBeTruthy();
});

// THE PAGE IS LINKED WHERE A PERSON FIRST READS ITS NAME: the first step names
// System users, so it carries the link and no button repeats it below.
test("the sheet links the vendor page on the step that names it, with no separate button", () => {
  const sheet = sheetOf(COMPANYS);
  fireEvent.click(within(sheet).getByRole("button", { name: /make it by hand/i }));
  const link = within(sheet).getByRole("link", {
    name: /Business settings then Users then System users/,
  });
  expect(link.closest("li")?.textContent).toMatch(/^Open Business settings/);
  expect(within(sheet).queryByRole("link", { name: /^Open System users/ })).toBeNull();
  expect(sheet.querySelectorAll(".crewlet-vendor-ui").length).toBeGreaterThan(5);
});

// THE BOX OFFERS WHAT THE ENGINE SAYS IT MAY: an identity it neither sets up nor
// replaces now draws no action. Mutation: draw one for every offered identity,
// and this fails.
test("an identity the engine offers no act on draws none", () => {
  boxOf({ ...atMeta("ready"), replace: false });
  expect(screen.queryByRole("button", { name: /Set up identity|Replace identity/ })).toBeNull();
});

// WHAT THE SHEET SENDS: made by Crewlet, or the token a person brought.
test("a check asks the engine to make the identity, or hands it the person's token", () => {
  expect(identityRequest({ made: true })).toEqual({ way: "made" });
  expect(identityRequest({ made: false, token: "fake-meta-token" })).toEqual({
    way: "handed_in",
    value: "fake-meta-token",
  });
});

// A REFUSED CHECK MARKS THE READ IT STOPPED AT, with the vendor's reason under
// it, and the reads after it as not run: never every read stopped, and never
// a later read failed while an earlier one is said done.
//
// Mutation: drop failed_at from verdictOf, and the sheet draws the last read
// failed and the refused first read done.
test("a refused check marks the read it stopped at, says why, and runs nothing after it", async () => {
  const reason = "Meta refuses every call as this system user until the business is verified.";
  const onCheck = vi.fn(async () =>
    verdictOf({
      outcome: "refused",
      summary: reason,
      failed_at: "token",
      steps: [{ id: "token", said: reason }],
      warnings: [{ action: "Verify the business in Business settings, then check again." }],
    }),
  );
  const sheet = sheetOf(COMPANYS, onCheck);
  await act(async () => {
    fireEvent.click(within(sheet).getByRole("button", { name: "Make it for me" }));
  });
  const reads = within(sheet).getByRole("list", { name: /Checking Growth's identity/ });
  const states = [...reads.querySelectorAll(":scope > li")].map(
    (li) => /crewlet-step-list__step--(\w+)/.exec(li.className)?.[1],
  );
  expect(states).toEqual(["done", "done", "done", "failed", "pending", "pending"]);
  expect(within(reads).getByText(reason)).toBeTruthy();
  expect(within(sheet).queryByText("The check did not finish")).toBeNull();
});

// THE VENDOR'S ANSWERS ARE KEPT UNDER THE READ THAT MADE THEM, so a role
// Crewlet could not tell says which answer disagreed.
test("verdictOf carries each read's reason and the vendor's answers to the sheet", () => {
  const v = verdictOf({
    outcome: "refused",
    summary: "Meta's answers fit no level.",
    failed_at: "accounts",
    steps: [
      {
        id: "accounts",
        said: "Meta's answers fit no level.",
        detail: "assigned_ad_accounts 200",
      },
    ],
  });
  expect(v.failedAt).toBe("accounts");
  expect(v.steps).toEqual({
    accounts: { note: "Meta's answers fit no level.", detail: "assigned_ad_accounts 200" },
  });
  expect(verdictOf({ outcome: "works", summary: "Works." })).not.toHaveProperty("failedAt");
});

// THE VERDICT SAYS WHAT HAPPENED, THE IDENTITY'S FACTS AND WHAT TO DO NEXT,
// and no read twice: each is said on its own step. An ID is in the mono face.
//
// Mutation: draw the facts as plain text, and the system user's ID reads as prose.
test("the verdict is the headline, the identity's facts and the next step", () => {
  const v = verdictOf({
    outcome: "refused",
    summary: "Meta's answers fit no level.",
    facts: [
      { label: "Identity", value: "100200300", identifier: true },
      { label: "Role needed", value: "Manage campaigns" },
      { label: "Business", value: "5550001", identifier: true },
    ],
    warnings: [{ action: "Check its ad accounts in Business settings." }],
  });
  render(<LayerHost>{v.view}</LayerHost>);
  expect(screen.getByText("Meta's answers fit no level.")).toBeTruthy();
  const facts = screen.getByText("Identity").closest("dl")!;
  expect(within(facts).getByText("Role needed")).toBeTruthy();
  expect(within(facts).getByText("100200300").className).toMatch(/mono/);
  expect(within(facts).getByText("Manage campaigns").className).not.toMatch(/mono/);
  expect(screen.getByText("Next step")).toBeTruthy();
  expect(screen.getByText("Check its ad accounts in Business settings.")).toBeTruthy();
});
