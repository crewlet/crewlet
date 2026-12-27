/**
 * The Set up sheet, where a person makes an agent's token at a vendor that lets
 * only a person make one (DigitalOcean), with the level's scopes, and pastes it
 * here.
 *
 * The invariants: an agent's token is made first and pasted second, the first
 * step naming what to press at the vendor and where; a rotate starts at the
 * paste; the field is masked and keeps saved logins out; Check and save is held
 * until there is a value; the engine's refusal stands beside the field and
 * keeps what was pasted; and an accepted token is cleared and the engine's
 * sentence shown.
 */

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { LayerHost } from "@crewlethq/ui";
import type { SetupVerdict } from "~/protocol/index.ts";
import { HandoffSheet } from "./HandoffSheet.tsx";
import {
  DIGITALOCEAN_LANE,
  DO_TOKENS_PAGE,
  digitaloceanAnswer,
  digitaloceanWaitingAnswer,
  seat,
} from "./fixtures.ts";
import { handoffOf, rotateHandoffOf, type Handoff, type HandoffStep, type Lane } from "./logic.ts";

afterEach(cleanup);

const PM = seat("pm", "PM", {});

/** PM's handoff as the tab reads it off the engine's wait. */
function handoff(
  step: HandoffStep,
  over?: Parameters<typeof digitaloceanWaitingAnswer>[1],
): Handoff {
  return handoffOf(
    DIGITALOCEAN_LANE,
    digitaloceanWaitingAnswer(step, over).seats[0]!.lanes.digitalocean!,
  )!;
}

/** A rotate of SRE's token, as the tab opens it: nothing waits on it. */
const rotate = (lane: Lane = DIGITALOCEAN_LANE): Handoff =>
  rotateHandoffOf(lane, digitaloceanAnswer().seats[1]!.lanes.digitalocean!)!;

function draw(
  handoff: Handoff,
  onPaste: (token: string) => Promise<SetupVerdict> = async () => ({
    outcome: "works",
    summary: "Works.",
  }),
  lane: Lane = DIGITALOCEAN_LANE,
) {
  const onClose = vi.fn();
  const paste = vi.fn(onPaste);
  render(
    <LayerHost>
      <HandoffSheet
        seat={PM}
        lane={lane}
        handoff={handoff}
        onClose={onClose}
        onPaste={paste}
        refusal={(err) => ({ said: err instanceof Error ? err.message : String(err) })}
      />
    </LayerHost>,
  );
  return { onClose, paste };
}

const sheet = () => screen.getByRole("dialog");
const press = (name: string) => fireEvent.click(within(sheet()).getByRole("button", { name }));
const steps = () =>
  within(within(sheet()).getByRole("list", { name: "Setting up PM on DigitalOcean" }))
    .getAllByRole("listitem")
    .map((li) => li.textContent ?? "");

// A NEW AGENT WALKS TWO STEPS: its token, made on DigitalOcean's form in the
// company's team with the name the engine sent and the level's scopes, then the
// paste. Mutation: start a new agent at the paste and nobody is told how to
// make what it asks for.
test("a new agent makes its token on the form, with the level's scopes, then pastes it", () => {
  draw(handoff("create"));
  expect(screen.getByText("Set up PM on DigitalOcean")).toBeTruthy();
  const walked = steps();
  expect(walked).toHaveLength(2);
  expect(walked[0]).toContain("Generate its token");
  expect(walked[1]).toContain("Paste it here");

  const token = within(sheet()).getByRole("region", { name: "Generate its token" });
  expect(token.textContent).toContain(
    "In the team menu at the top of the control panel, switch to acme. Then choose Generate New Token and fill it in.",
  );
  expect(within(token).getByText("crewlet-acme-pm-operate")).toBeTruthy();
  expect(within(token).getByRole("button", { name: "Copy the token's name" })).toBeTruthy();
  expect(within(token).getByText("Custom Scopes")).toBeTruthy();
  expect(
    within(token).getByText("Never choose Full Access or Read Only: Crewlet refuses both."),
  ).toBeTruthy();

  const ticking = within(token).getByRole("list", { name: "Ticking the DigitalOcean scopes" });
  const items = within(ticking)
    .getAllByRole("listitem")
    .map((li) => li.textContent ?? "");
  expect(items[0]).toBe("Under Quick bulk scope select, choose Select all Reads.");
  expect(items[1]).toBe(
    "Untick these. Crewlet refuses a token that holds any of them: billing:read, security:read.",
  );
  expect(items[2]).toBe("Untick these too. Agents do not need them: genai:read.");
  expect(items[3]).toContain("The whole section, then untick droplet:admin");
  expect(items[3]).toContain("project:assign_resource");
  expect(items[3]).toContain(
    "Never use Select all Creates, Updates or Deletes: they select scopes Crewlet refuses.",
  );
  expect(token.textContent).toContain("choose Add scopes and continue");
  expect(token.textContent).not.toContain("Alex on acme");
  expect(token.textContent).toContain("DigitalOcean shows the token once");
  const open = within(token).getByRole("link", { name: /Open DigitalOcean/ });
  expect(open.getAttribute("href")).toBe(DO_TOKENS_PAGE);
  expect(open.getAttribute("target")).toBe("_blank");

  press("Continue");
  expect(within(sheet()).getByLabelText("Token")).toBeTruthy();
  press("Back");
  expect(within(sheet()).getByRole("region", { name: "Generate its token" })).toBeTruthy();
});

// THE PASTE IS A SECRET: masked, and no browser or password manager offers a
// saved login into it. Mutation: drop type=password and every attribute goes.
test("the token field is masked and keeps saved logins out", () => {
  draw(handoff("mint"));
  press("Continue");
  const field = within(sheet()).getByLabelText("Token") as HTMLInputElement;
  expect(field.type).toBe("password");
  expect(field.getAttribute("autocomplete")).toBe("new-password");
  expect(field.hasAttribute("data-1p-ignore")).toBe(true);
  expect(field.getAttribute("data-lpignore")).toBe("true");
});

// A TOKEN DIGITALOCEAN NO LONGER TAKES IS A NEW ONE, made on the form again.
// Mutation: call every wait a set-up and an agent that had a token reads as new.
test("a refused token asks for a new one, starting at the form", () => {
  draw(handoff("mint"));
  expect(screen.getByText("New token for PM")).toBeTruthy();
  expect(steps()).toHaveLength(2);
  const token = within(sheet()).getByRole("region", { name: "Generate a new token" });
  expect(within(token).getByText("Custom Scopes")).toBeTruthy();
});

// NOTHING IS SENT WITHOUT A VALUE. Mutation: drop the hold and an empty paste
// reaches the engine.
test("Check and save is held until a token is pasted", () => {
  const { paste } = draw(handoff("mint"));
  press("Continue");
  const save = within(sheet()).getByRole("button", { name: "Check and save" });
  expect(save.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(save);
  expect(paste).not.toHaveBeenCalled();
});

// A REFUSAL IS THE ENGINE'S SENTENCE BESIDE THE FIELD, named by it to a screen
// reader, with what was pasted kept so it can be read again. Typing clears it.
// Mutation: drop the FormField's error and the sentence is nowhere.
test("a refusal stands beside the field and keeps the value", async () => {
  const refusal = "This token lacks droplet:create, which Operate needs.";
  const { paste } = draw(handoff("mint"), async () => {
    throw new Error(refusal);
  });
  press("Continue");
  const field = within(sheet()).getByLabelText("Token") as HTMLInputElement;
  fireEvent.change(field, { target: { value: "token-for-tests" } });
  press("Check and save");
  await waitFor(() => expect(within(sheet()).getByText(refusal)).toBeTruthy());
  expect(paste).toHaveBeenCalledWith("token-for-tests");
  expect(field.getAttribute("aria-invalid")).toBe("true");
  const said = within(sheet()).getByText(refusal);
  expect(field.getAttribute("aria-describedby")?.split(" ")).toContain(said.id);
  expect(field.value).toBe("token-for-tests");
  fireEvent.change(field, { target: { value: "token-for-tests-2" } });
  expect(within(sheet()).queryByText(refusal)).toBeNull();
});

// A REFUSAL'S REMEDY IS ITS OWN ACTION, and goes with the refusal when the value
// changes. Mutation: join them on the field's error and the callout is gone.
test("a refused token says what was wrong at the field and what to do below it", async () => {
  render(
    <LayerHost>
      <HandoffSheet
        seat={PM}
        lane={DIGITALOCEAN_LANE}
        handoff={handoff("mint")}
        onClose={() => {}}
        onPaste={async () => {
          throw new Error("refused");
        }}
        refusal={() => ({
          said: "DigitalOcean did not accept this token.",
          action: "It may have expired or been deleted. Create a new token and paste it.",
        })}
      />
    </LayerHost>,
  );
  press("Continue");
  const field = within(sheet()).getByLabelText("Token");
  fireEvent.change(field, { target: { value: "token-for-tests" } });
  press("Check and save");
  const action = await within(sheet()).findByText(/^It may have expired or been deleted\./);
  expect(action.closest(".crewlet-callout--danger")).toBeTruthy();
  const said = within(sheet()).getByText("DigitalOcean did not accept this token.");
  expect(field.getAttribute("aria-describedby")?.split(" ")).toContain(said.id);
  fireEvent.change(field, { target: { value: "token-for-tests-2" } });
  expect(within(sheet()).queryByText(/^It may have expired or been deleted\./)).toBeNull();
});

// AN ACCEPTED TOKEN IS GONE FROM THE SHEET, and the engine says what it
// checked and kept, the way a Test says it. Mutation: keep the field after
// success and the value stays, or draw only the summary and the facts go.
test("an accepted token is cleared and the engine's verdict is shown", async () => {
  const { onClose } = draw(handoff("mint"), async () => ({
    outcome: "works",
    summary: "Works. The token is sealed for this agent.",
    facts: [
      { label: "Team", value: "acme" },
      { label: "Sealed as", value: "DIGITALOCEAN_TOKEN_PM" },
    ],
  }));
  press("Continue");
  fireEvent.change(within(sheet()).getByLabelText("Token"), {
    target: { value: "token-for-tests" },
  });
  fireEvent.submit(within(sheet()).getByLabelText("Token").closest("form")!);
  await waitFor(() => expect(within(sheet()).getByText(/^Works\./)).toBeTruthy());
  expect(within(sheet()).getByText("acme").closest("dd")).toBeTruthy();
  expect(within(sheet()).getByText("DIGITALOCEAN_TOKEN_PM")).toBeTruthy();
  expect(within(sheet()).queryByLabelText("Token")).toBeNull();
  expect(document.body.innerHTML).not.toContain("token-for-tests");
  press("Done");
  expect(onClose).toHaveBeenCalled();
});

// A ROTATE STARTS AT THE PASTE, its token step one step back for a person who
// has not made the new token yet, opening the lane's own page at the vendor,
// since a rotate waits on nothing. The token is renewed IN PLACE: Regenerate
// Token on its own row keeps its name and scopes, so the form is not asked for
// again. Mutation: start a rotate at the token, or drop the regenerate words
// and the rotate walks the whole form.
test("a rotate starts at the paste, with regenerating the token on its row one step back", () => {
  draw(rotate());
  expect(screen.getByText("New token for PM")).toBeTruthy();
  expect(within(sheet()).getByLabelText("Token")).toBeTruthy();
  press("Back");
  const token = within(sheet()).getByRole("region", { name: "Regenerate its token" });
  expect(token.textContent).toContain(
    "open the menu on the row of crewlet-acme-sre-operate and choose Regenerate Token. The token keeps its name and scopes.",
  );
  expect(within(token).queryByText("Custom Scopes")).toBeNull();
  expect(
    within(token)
      .getByRole("link", { name: /Open DigitalOcean/ })
      .getAttribute("href"),
  ).toBe(DO_TOKENS_PAGE);
});

// NO PAGE, NO LINK: where neither the wait nor the lane names the vendor's
// page, the step says where in words and draws no Open DigitalOcean to nowhere.
test("a step with no page at the vendor draws no Open DigitalOcean", () => {
  draw(rotate({ ...DIGITALOCEAN_LANE, action_url: undefined }));
  press("Back");
  const token = within(sheet()).getByRole("region", { name: "Regenerate its token" });
  expect(within(token).queryByText(/Open DigitalOcean/)).toBeNull();
});

// WITHOUT THE ENGINE'S NAME, NO NAME: the token's owner is never offered as
// the name to type, and nothing is there to copy. Mutation: fall back to the
// observed account and "Alex on acme" becomes the token's name.
test("a token the engine did not name is offered no name", () => {
  draw(handoff("mint", { named: false }));
  expect(screen.getByText("New token for PM")).toBeTruthy();
  const token = within(sheet()).getByRole("region", { name: "Generate a new token" });
  expect(within(token).queryByRole("button", { name: /^Copy/ })).toBeNull();
  expect(token.textContent).not.toContain("Alex on acme");
});

// THE TEAM IS NAMED WHERE THE ENGINE SENT IT, and said plainly where not.
test("without the team, the sheet says to switch to the team Crewlet is connected to", () => {
  draw(handoff("create"), undefined, { ...DIGITALOCEAN_LANE, vendor_account: undefined });
  const token = within(sheet()).getByRole("region", { name: "Generate its token" });
  expect(token.textContent).toContain("switch to the team Crewlet is connected to.");
});
