/**
 * The setup form renders a form from data, and never renders a value.
 *
 * The invariant worth breaking a build over is the second one: no route the
 * engine serves returns a credential, so any value on this page would have to
 * have come from somewhere it should not have.
 *
 * # `baseElement`, not `container`
 *
 * The form is drawn in place, in the tool's own pane, but a picker's option
 * list is a LAYER that renders into the layer host's container rather than
 * beside its trigger (see `render` below). So these tests query
 * `baseElement`, which is `document.body` and holds the form and every layer
 * it opens, rather than `container`, which would see the form and none of
 * what it opened.
 */

import { useState, type ReactElement } from "react";
import {
  act,
  cleanup,
  fireEvent,
  render as rtlRender,
  screen,
  within,
} from "@testing-library/react";

// uilet's PROVIDER, which is the one `app/App.tsx` mounts now. Our own
// context is no longer supplied anywhere, so a form tested under it would
// pass while writing its confirmation into a hook nothing is listening to.
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import { afterEach, expect, test, vi } from "vitest";
import {
  HELD,
  SetupForm,
  answerIn,
  exampleIn,
  fieldsFor,
  gateOpen,
  neededField,
  shownField,
} from "./SetupForm.tsx";
import { fillTemplate, vendorLink } from "./places.ts";
import type { SetupRequirement, SetupToolState, SetupVerdict } from "~/protocol/index.ts";
import { eventually, settled } from "~/test/settle.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { STILL_WORKING } from "~/lib/waiting.ts";

function req(over: Partial<SetupRequirement>): SetupRequirement {
  return {
    field: "f",
    label: "F",
    kind: "text",
    config_path: "integrations.pager.f",
    required: true,
    present: false,
    resolved: false,
    ...over,
  };
}

const tool: SetupToolState = {
  key: "pager",
  configured: false,
  enabled: false,
  satisfied: false,
  agents_waiting: [],
  inbound_path: "/webhooks/pager",
  public_url: "https://engine.example.com/webhooks/pager",
  requirements: [
    req({
      field: "enabled",
      label: "Accept Pager deliveries",
      kind: "toggle",
      config_path: "integrations.pager.enabled",
    }),
    req({
      field: "webhook_token",
      label: "Shared token",
      kind: "secret",
      mintable: true,
      secret_name: "PAGER_WEBHOOK_TOKEN",
      config_path: "integrations.pager.webhook_token",
      blocks: "credential_missing",
    }),
    req({
      field: "route_to",
      label: "Fallback seat",
      kind: "handle",
      config_path: "integrations.pager.route_to",
      blocks: "credential_missing",
      // THE DEFAULT THE ENGINE ACTUALLY DECLARES. Every choice field ships
      // one (TestEveryChoiceOpensOnAnAnswer pins it), so a fixture without
      // one describes a form this product cannot render.
      default: "none",
      choices: [
        { value: "none", label: "None: dismiss alerts nobody owns" },
        { value: "sre-lead", label: "sre-lead" },
      ],
    }),
    req({
      field: "handle_tag",
      label: "Owner tag key",
      required: false,
      config_path: "integrations.pager.handle_tag",
    }),
  ],
};

function stubFetch(handler: (path: string, init?: RequestInit) => Response) {
  const spy = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input), "http://engine.test").pathname;
    return Promise.resolve(handler(path, init));
  });
  Object.defineProperty(globalThis, "fetch", { writable: true, value: spy });
  return spy;
}

/**
 * The form's WRITE, which is not always its first request.
 *
 * It reads the company's sealed entry NAMES when it opens, so typing `$` in
 * a box can offer them, and a test indexing calls[0] was asserting against
 * that read. What every one of these is about is what the form SENDS, so
 * they ask for it by method rather than by position.
 */
function sent(spy: ReturnType<typeof stubFetch>): RequestInit | undefined {
  for (const [, init] of spy.mock.calls) {
    const method = String(init?.method ?? "GET").toUpperCase();
    if (method !== "GET") return init;
  }
  return undefined;
}

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  localStorage.clear();
  vi.restoreAllMocks();
});

// EVERY WORD COMES FROM THE ENGINE. Nothing about any third-party app is in the
// component, which is what makes adding one a Go change and no screen work.

/**
 * Render inside a layer host, the way `App.tsx` mounts one.
 *
 * NOT A TEST CONVENIENCE. A picker's option list, like a dialog, is a LAYER:
 * it renders into the host's container rather than beside its trigger, so
 * without one the list opens (`aria-expanded` really does turn true) and
 * its options are nowhere in the document. A suite that mounted no host would
 * assert against a control whose every choice is unreachable, which is a state
 * the product cannot be in and a test can sit in indefinitely.
 */
function render(ui: ReactElement): ReturnType<typeof rtlRender> {
  return rtlRender(ui, { wrapper: LayerHost });
}

/**
 * What a picker is showing, as the reader reads it.
 *
 * THE LABEL RATHER THAN THE VALUE, because there is no longer a value to
 * read: a choice field draws uilet's LISTBOX, whose trigger is a button
 * carrying the chosen option's own words. That is not a weaker assertion than
 * the `(… as HTMLSelectElement).value` these replaced; it is the stronger
 * one, since a value the control holds and never shows is a value the
 * operator cannot act on. It is also what caught the reason for the change:
 * the listbox is the only mode that can draw a choice's second line, and a
 * native `<option>` was silently dropping the sentence the engine sends to
 * tell two choices apart.
 */
function showing(label: RegExp | string): string {
  return (screen.getByLabelText(label) as HTMLElement).textContent ?? "";
}

/**
 * Open a picker and press one of its options, by the words on it.
 *
 * MOUSEDOWN, NOT CLICK, and this is measured rather than assumed: uilet's
 * listbox commits on `mousedown`, which is the only choice that works: a
 * popup that waited for `click` would have the trigger's own blur close the
 * list out from under the press. `fireEvent.click` on an option fires and
 * changes nothing, which is the shape that would have left these tests
 * asserting against a form nobody had touched.
 */
function choose(trigger: HTMLElement, option: RegExp | string): void {
  fireEvent.click(trigger);
  const wants =
    typeof option === "string"
      ? (text: string) => text.startsWith(option)
      : (text: string) => option.test(text);
  const found = screen.getAllByRole("option").find((o) => wants(o.textContent ?? ""));
  if (!found) throw new Error(`no option matching ${String(option)}`);
  fireEvent.mouseDown(found);
}

test("the form is rendered from the requirement list", () => {
  render(
    <SetupForm
      sections={[{ name: "Pager", tool }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByText("Fallback seat")).toBeDefined();
  expect(screen.getByText("Owner tag key")).toBeDefined();
  expect(screen.getByText(/Accept Pager deliveries/)).toBeDefined();
});

// A VALUE IN THE WRONG FORM IS MARKED AS ITS FIELD IS LEFT, in the module's own
// words, and typing over it takes the mark off. Mutation: judge at the save alone.
test("a value in the wrong form is marked once its field is left, and can still be saved", async () => {
  const id = req({
    field: "org",
    label: "Organization ID",
    kind: "text",
    config_path: "modules.cloud.settings.org",
    format: "three small letters",
    pattern: "(?:[a-z]){3,3}",
  });
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: { ...tool, requirements: [id] } }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const box = screen.getByLabelText(/Organization ID/);
  const wrong = "Organization ID has to be three small letters.";
  fireEvent.change(box, { target: { value: "acme" } });
  expect(screen.queryByText(wrong)).toBeNull();
  fireEvent.blur(box);
  expect(screen.getByText(wrong)).toBeTruthy();
  fireEvent.change(box, { target: { value: "acm" } });
  expect(screen.queryByText(wrong)).toBeNull();
  fireEvent.blur(box);
  expect(screen.queryByText(wrong)).toBeNull();
  // THE ENGINE ALONE REFUSES: with the mark there, the value is sent.
  const spy = stubFetch(() => engineJson({ code: "invalid_input", message: "No." }, 400));
  fireEvent.change(box, { target: { value: "acme" } });
  fireEvent.blur(box);
  expect(screen.getByText(wrong)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: /^(Save|Connect)/ }));
  await eventually(() => expect(String(sent(spy)?.body)).toContain('"acme"'));
});

// WORDS THAT QUOTE A VALUE QUOTE NONE THAT CAN'T BE ONE: until what is typed is right they
// say what they said before, and a link waits as it does for an empty box. Mutation: fill
// them with whatever is typed.
test("a hint keeps its example, and a link waits, until what is typed is right", () => {
  const prefix = req({
    field: "prefix",
    label: "Start of the usernames",
    config_path: "modules.cloud.settings.prefix",
    default: "crewlet",
    format: "small letters",
    pattern: "(?:[a-z])+",
    hint: [
      { text: "Ada is {prefix}-ada, on " },
      { text: "their page", url: "https://code.example.com/{prefix}" },
      { text: "." },
    ],
  });
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: { ...tool, requirements: [prefix] } }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const box = screen.getByLabelText(/Start of the usernames/);
  fireEvent.change(box, { target: { value: "Our Bots!" } });
  expect(document.body.textContent).toContain("Ada is crewlet-ada, on their page.");
  expect(screen.queryByRole("link", { name: /their page/ })).toBeNull();
  fireEvent.change(box, { target: { value: "ourbots" } });
  expect(document.body.textContent).toContain("Ada is ourbots-ada, on ");
  expect(screen.getByRole("link", { name: /their page/ }).getAttribute("href")).toBe(
    "https://code.example.com/ourbots",
  );
});

// WHAT A PERSON RUNS OR PASTES IS CALLED WHAT ITS ROW IS CALLED, and only a script has a
// last line to paste. Mutation: say "block", or ask for the last line of a policy.
test.each([
  [
    "sh",
    "Setup script",
    "The setup script changed",
    "You changed Short name. Run the new setup script, then paste its new last line into Trust anchor.",
  ],
  [
    "json",
    "Trust policy",
    "The trust policy changed",
    "You changed Short name. Paste the new trust policy at Acme Cloud, then check Trust anchor.",
  ],
])("a change to what a %s text is written from says what to do", (language, label, title, said) => {
  stubFetch(() => engineJson({ public: { text: "trust", language, live: true } }, 200));
  const slug = req({ field: "slug", label: "Short name", config_path: "a.slug", connect: true });
  const key = req({
    field: "authority",
    label,
    kind: "secret",
    config_path: "a.authority",
    connect: true,
    mintable: true,
    present: true,
    public: { text: "trust", language, drawn_from: ["slug"], live: true },
  });
  const anchor = req({
    field: "anchor",
    label: "Trust anchor",
    config_path: "a.anchor",
    connect: true,
    present: true,
    value: "acme:1:anchor/a",
    printed_by: "authority",
  });
  render(
    <SetupForm
      sections={[
        {
          name: "Acme Cloud",
          tool: { ...tool, configured: true, requirements: [slug, key, anchor] },
        },
      ]}
      title="Acme Cloud"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText(/Short name/), { target: { value: "acme" } });
  expect(screen.getByText(title)).toBeTruthy();
  expect(screen.getByText(said)).toBeTruthy();
});

// NOBODY IS SENT TO RUN WHAT ISN'T THERE: with the answer emptied there is no script, and
// only what it waits for is said. Mutation: say that it changed whether or not there is one.
test("a script that waits for an answer is not said to have changed", async () => {
  const script = { text: "trust", language: "sh", drawn_from: ["slug"], live: true };
  stubFetch((_, init) =>
    engineJson(
      String(init?.body).includes('"acme"')
        ? { public: script }
        : { needs: "Type the Short name first." },
      200,
    ),
  );
  const asked = { config_path: "a.slug", connect: true, present: true };
  const slug = req({ ...asked, field: "slug", label: "Short name", value: "acm" });
  const key = req({
    ...asked,
    field: "authority",
    label: "Setup script",
    kind: "secret",
    mintable: true,
    public: script,
  });
  const anchor = req({
    ...asked,
    field: "anchor",
    label: "Trust anchor",
    value: "acme:1:anchor/a",
    printed_by: "authority",
  });
  render(
    <SetupForm
      sections={[
        {
          name: "Acme Cloud",
          tool: { ...tool, configured: true, requirements: [slug, key, anchor] },
        },
      ]}
      title="Acme Cloud"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const box = screen.getByLabelText(/Short name/);
  fireEvent.change(box, { target: { value: "" } });
  await eventually(() => expect(screen.getByText("Type the Short name first.")).toBeTruthy());
  expect(screen.queryByText("The setup script changed")).toBeNull();
  fireEvent.change(box, { target: { value: "acme" } });
  await eventually(() => expect(screen.getByText("The setup script changed")).toBeTruthy());
  expect(screen.queryByText("Type the Short name first.")).toBeNull();
});

// A MARK IS NO ANSWER LEFT OUT, which is what the banner counts after a press on
// Save. Mutation: put the mark among the errors that a save left.
test("a value in the wrong form is not counted among the answers not filled in", () => {
  const org = req({
    field: "org",
    label: "Organization ID",
    config_path: "modules.cloud.settings.org",
    format: "three small letters",
    pattern: "(?:[a-z]){3,3}",
  });
  const region = req({ field: "region", label: "Region", config_path: "modules.cloud.region" });
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: { ...tool, requirements: [org, region] } }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText(/Organization ID/), { target: { value: "abc" } });
  fireEvent.click(screen.getByRole("button", { name: /^(Save|Connect)/ }));
  expect(screen.getByText("One answer is not filled in yet.")).toBeTruthy();
  const box = screen.getByLabelText(/Organization ID/);
  fireEvent.change(box, { target: { value: "acme" } });
  fireEvent.blur(box);
  expect(screen.getByText("Organization ID has to be three small letters.")).toBeTruthy();
  expect(screen.getByText("One answer is not filled in yet.")).toBeTruthy();
});

// A MINTABLE SECRET HAS NO INPUT. Asking a person to invent a shared token is
// asking them to invent a password.
test("a mintable secret is not on the form at all", () => {
  const { baseElement } = render(
    <SetupForm
      sections={[{ name: "Pager", tool }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  // NO ROW, not a row without an input. It was a label over a sentence
  // saying the engine would handle it, which is the engine narrating its own
  // plumbing in the middle of a form somebody is filling in.
  expect(screen.queryByText("Shared token")).toBeNull();
  expect(screen.queryByText(/generates this/)).toBeNull();
  expect(baseElement.querySelectorAll('input[type="password"]').length).toBe(0);
});

// A MINTED VALUE WITH A HALF A PERSON CARRIES shows that half, as the engine
// renders it, and never an input: a signing key minted on the first save has
// a row that is then the setup block holding its public key, for a person to
// run at the app. Before it is minted there is nothing to show.
test("a minted value's public view is shown as the engine renders it, never as an input", () => {
  const block = "vendor keys upload --account acme <<'EOF'\n{\"keys\": []}\nEOF";
  const vendor = (minted: boolean): SetupToolState => ({
    ...tool,
    key: "vendor",
    requirements: [
      req({
        field: "account",
        label: "Account",
        kind: "id",
        config_path: "integrations.vendor.provisioning.account",
      }),
      req({
        field: "signing_key",
        label: "Signing key",
        kind: "secret",
        mintable: true,
        present: minted,
        hint: [
          { text: "Run this block in the " },
          { text: "app's shell", url: "https://vendor.example.com/shell" },
          { text: "." },
        ],
        more: [{ text: "The vendor holds only the public half." }],
        check_note: "It is tested with the key ID.",
        config_path: "integrations.vendor.provisioning.signing_key",
        ...(minted ? { public: { text: block, language: "sh" } } : {}),
      }),
      req({
        field: "key_id",
        label: "Key ID",
        kind: "id",
        config_path: "integrations.vendor.provisioning.key_id",
      }),
    ],
  });
  const form = (minted: boolean) => (
    <SetupForm
      sections={[{ name: "The vendor", tool: vendor(minted) }]}
      title="The vendor"
      onClose={() => {}}
      onDone={() => {}}
    />
  );
  const { baseElement, rerender } = render(form(false));
  expect(screen.queryByText("Signing key")).toBeNull();
  rerender(form(true));
  const group = screen.getByRole("group", { name: "Signing key" });
  expect(group.textContent).toContain("vendor keys upload --account acme");
  expect(group.textContent).toMatch(/Run this block in the app's shell.*\(opens in a new tab\)\./);
  // ONE RENDERER FOR BOTH KINDS OF ROW: the block's words keep their link
  // and their check note, which the block's own renderer once dropped.
  // Mutation: render the block's hint as plain text and the link is gone.
  expect(
    within(group)
      .getByRole("link", { name: /^app's shell/ })
      .getAttribute("href"),
  ).toBe("https://vendor.example.com/shell");
  fireEvent.click(within(group).getByRole("button", { name: "More" }));
  expect(group.textContent).toContain(
    "The vendor holds only the public half. It is tested with the key ID.",
  );
  expect(within(group).getByRole("button", { name: /Copy/ })).toBeTruthy();
  expect(within(group).queryByRole("textbox")).toBeNull();
  expect(baseElement.querySelectorAll('input[type="password"]').length).toBe(0);
  expect(screen.getByLabelText(/Account/)).toBeTruthy();
  expect(screen.getByLabelText(/Key ID/)).toBeTruthy();
});

// A HELD CREDENTIAL SHOWS THAT IT IS HELD, and never what it is.
//
// The engine does not send a credential back, so an empty box under a
// required label read as an unanswered question on a form that is already
// complete. The dots say "there is one", which is the only thing this
// process actually knows.
test("a stored credential shows the dots as a PLACEHOLDER, never a value", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Forge",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({
                field: "admin_token",
                label: "Group Owner token",
                kind: "secret",
                secret_name: "FORGE_ADMIN_TOKEN",
                required: true,
                present: true,
              }),
            ],
          },
        },
      ]}
      title="Forge"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const input = screen.getByLabelText("Group Owner token") as HTMLInputElement;
  // EMPTY, WITH THE DOTS AS THE PLACEHOLDER. Seeded as the VALUE, the
  // sentinel had to be recognised on the way out by an exact string compare
  // so any edit that left the box holding something other than exactly
  // those sixteen characters submitted the whole string as the credential,
  // and two ordinary gestures did that: typing at the caret without
  // select-all, and the ${NAME} completion, which keeps everything before
  // the `$`.
  expect(input.value).toBe("");
  expect(input.placeholder).toBe(HELD);
  expect(input.type).toBe("password");
  // Still required, because the app says so and that does not change once a
  // company has answered it.
  expect(screen.queryByText("(optional)")).toBeNull();
  // And the form says nothing about where it is kept.
  expect(screen.queryByText(/Stored as/)).toBeNull();
  expect(screen.queryByText(/FORGE_ADMIN_TOKEN/)).toBeNull();
});

// AND LEAVING THE DOTS ALONE WRITES NOTHING. Submitting the placeholder
// would rewrite a working key with sixteen bullet characters.
test("untouched dots are not submitted", async () => {
  const spy = stubFetch(
    () => new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 }),
  );
  render(
    <SetupForm
      sections={[
        {
          name: "Forge",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({ field: "admin_token", label: "Owner token", kind: "secret", present: true }),
              req({
                field: "url",
                label: "Instance",
                kind: "url",
                present: true,
                value: "https://g",
              }),
            ],
          },
        },
      ]}
      title="Forge"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText("Instance"), {
    target: { value: "https://forge.example.org" },
  });
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  await eventually(() => expect(spy).toHaveBeenCalled());

  const body = JSON.parse(String(sent(spy)?.body)) as {
    values: Record<string, string>;
  };
  expect(body.values.url).toBe("https://forge.example.org");
  expect("admin_token" in body.values).toBe(false);
});

// AN ADDRESS SOMEBODY EMPTIED IS NO ADDRESS. The kit's box draws the scheme in front of
// what is typed, and reports `https://` for a box with nothing in it. Mutation: take what
// the box reports as it comes.
test.each([
  ["the company's own", { present: true, value: "https://forge.example.com" }, [""]],
  ["the one offered", { default: "https://forge.example.com" }, []],
])("an optional address emptied of %s is sent empty", async (_, holds, tested) => {
  const bodies: { values?: Record<string, string> }[] = [];
  stubFetch((path, init) => {
    if (String(init?.method ?? "GET").toUpperCase() === "GET") return engineJson({}, 200);
    bodies.push(JSON.parse(String(init?.body)));
    return path.endsWith("/verify")
      ? engineJson({ outcome: "works", summary: "Forge has it." }, 200)
      : engineJson({ revision_id: "r", wrote_secrets: [] }, 201);
  });
  const url = req({
    field: "url",
    label: "Forge address",
    kind: "url",
    connect: true,
    required: false,
    ...holds,
  });
  const group = req({ field: "group", label: "Group", connect: true, checkable: true });
  render(
    <SetupForm
      sections={[
        {
          name: "Forge",
          tool: { ...tool, requirements: [url, { ...group, check_with: ["url"] }] },
        },
      ]}
      title="Forge"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const box = screen.getByLabelText(/Forge address/) as HTMLInputElement;
  fireEvent.change(box, { target: { value: "" } });
  expect(box.value).toBe("");
  fireEvent.change(screen.getByLabelText("Group"), { target: { value: "acme" } });
  fireEvent.click(screen.getByRole("button", { name: /^Test/ }));
  await screen.findByText("Forge has it.");
  fireEvent.click(screen.getByRole("button", { name: "Connect" }));
  await eventually(() => expect(bodies).toHaveLength(2));
  // A test is told of an emptied box only where the company holds something for it.
  expect(bodies[0]!.values?.url).toBe(tested[0]);
  expect(bodies[1]!.values?.url).toBe("");
});

// TWO SURFACES, ONE FIELD NAME, TWO DIFFERENT VALUES.
//
// Keyed on the name alone the second section's value overwrites the first's,
// and saving writes it into the first's block.
test("a field name shared by two surfaces holds two values", () => {
  const surface = (key: string, label: string, value: string) => ({
    ...tool,
    key,
    configured: true,
    requirements: [req({ field: "url", label, kind: "url", connect: true, present: true, value })],
  });
  render(
    <SetupForm
      sections={[
        { name: "Tasks", tool: surface("tasks", "Tasks site", "https://acme.example.com") },
        {
          name: "Pages",
          tool: surface("pages", "Pages site", "https://acme.example.com/wiki"),
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  // Without the scheme, which a url field wears as an affix rather than
  // holding in the box. What this asserts is that the two boxes hold
  // DIFFERENT values, which is what one field name across two surfaces got
  // wrong.
  expect((screen.getByLabelText("Tasks site") as HTMLInputElement).value).toBe("acme.example.com");
  expect((screen.getByLabelText("Pages site") as HTMLInputElement).value).toBe(
    "acme.example.com/wiki",
  );
});

// A HIDDEN FIELD IS WRITTEN WITHOUT BEING ASKED FOR.
//
// Connecting an integration and leaving it switched off is not a thing
// anybody means, so the toggle was a control whose only sensible answer was
// the one it already had. Dropping it from the form must not drop it from
// the submission: the block needs the field, and a company that has just
// connected an app wants its route open.
test("a hidden field is submitted from its default and never rendered", async () => {
  const spy = stubFetch(
    () => new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 }),
  );
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [
              req({
                field: "site",
                label: "Pager region",
                kind: "text",
                connect: true,
                required: false,
              }),
              req({
                field: "enabled",
                label: "Accept Pager deliveries",
                kind: "toggle",
                hidden: true,
                default: "true",
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.queryByText("Accept Pager deliveries")).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  await eventually(() => expect(spy).toHaveBeenCalled());
  const body = JSON.parse(String(sent(spy)?.body)) as {
    values: Record<string, string>;
  };
  expect(body.values.enabled).toBe("true");
});

// A LINK THAT NEEDS AN ANSWER IS NOT A LINK UNTIL IT HAS ONE.
//
// A vendor's keys may live at an address per organization, so until somebody
// has typed its id there is no page to open, and a link to the console's front
// door sends them somewhere they then have to navigate out of, which is worse
// than no link at all.
test("a templated vendor link waits for the field it needs", () => {
  const url = "https://admin.example.com/o/{org_id}/api-keys";
  const at = (org_id = "") => vendorLink(url, (field) => ({ org_id })[field] ?? "");
  expect(at()).toBe("");
  expect(at("   ")).toBe("");
  expect(at("f124-abc")).toBe("https://admin.example.com/o/f124-abc/api-keys");
  // AND AN ANSWER IS ESCAPED, because it lands in a path.
  expect(at("a/b")).toBe("https://admin.example.com/o/a%2Fb/api-keys");
  // A plain link is untouched.
  expect(vendorLink("https://example.com/keys", () => "")).toBe("https://example.com/keys");
});

// CONNECT FIELDS COME FIRST, AND NOTHING IS HIDDEN.
//
// This used to assert the opposite half (that a finding narrowed the form to
// the fields clearing it) over an argument nothing ever passed, because the
// Fix control that would have passed it was removed. What the function
// actually promises is an ordering: the person pasting an API key finds it at
// the top, and the person changing a fallback seat can still reach it.
test("connect fields come first and every field survives", () => {
  // DECLARED OUT OF ORDER ON PURPOSE, and not read off the shared fixture.
  // That fixture already lists its connect fields first, so asserting against
  // its own order passes whatever this function does. The first version of
  // this test did exactly that and stayed green when the partition was
  // deleted. A list the partition has to actually move is the only one that
  // can fail.
  const reqs = [
    req({ field: "handle_tag", connect: false }),
    req({ field: "webhook_token", connect: true }),
    req({ field: "route_to", connect: false }),
    req({ field: "site", connect: true }),
  ];

  const shown = fieldsFor(reqs);

  expect(shown.map((r) => r.field)).toEqual(["webhook_token", "site", "handle_tag", "route_to"]);
  // AND THE ORDER WITHIN EACH GROUP SURVIVES, which is the other half: a
  // stable partition, so an app's own declared sequence is not reshuffled.
  expect(shown.length).toBe(reqs.length);
});

// THE SUBMISSION SENDS A MINT REQUEST, NOT A VALUE, and sends nothing for a
// field the operator did not touch.
test("submitting asks for the mint and sends only what was filled in", async () => {
  const spy = stubFetch(
    () => new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 }),
  );
  render(
    <SetupForm
      sections={[{ name: "Pager", tool }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  await eventually(() => expect(spy).toHaveBeenCalled());

  const init = sent(spy);
  const body = JSON.parse(String(init?.body)) as {
    values: Record<string, string>;
    generate: string[];
  };
  expect(body.generate).toEqual(["webhook_token"]);
  // The toggle defaults on, because connecting something and leaving it off
  // is not what the button says.
  expect(body.values.enabled).toBe("true");
  // Nothing was typed into this, so nothing is sent: a field sent back
  // unchanged is a field rewritten for no reason.
  expect(body.values.handle_tag).toBeUndefined();
  // A SEEDED DEFAULT IS SENT, THOUGH, and that is the contract rather than an
  // exception to it: a default is offered on screen, so it is submitted as
  // what was on screen. Withheld, the form would show an answer and store a
  // different one. See `seed`.
  expect(body.values.route_to).toBe("none");
});

// A LITERAL REFUSAL LANDS ON THE FIELD, not in a banner nobody connects to an
// input.
test("a literal_in_config refusal is shown against its field", async () => {
  stubFetch(() =>
    engineJson(
      {
        error: "literal_in_config",
        path: "integrations.pager.webhook_token",
      },
      409,
    ),
  );
  render(
    <SetupForm
      sections={[{ name: "Pager", tool }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  // IN THE BANNER, because this is the one field with no row to sit under:
  // a generated credential is exactly what the engine refuses this way, and
  // the operator never sees the slot it will not overwrite. Beside a field
  // that is not rendered, the refusal was invisible.
  expect(await screen.findByText(/holds a value at/)).toBeDefined();
  expect(screen.getByText(/integrations.pager.webhook_token/)).toBeDefined();
});

// A SAVED LOGIN IS NEVER OFFERED INTO A CREDENTIAL. Chrome ignored
// autocomplete="off" on the provisioner token's password field and filled the
// person's own sign-in password, which Connect would then have sealed as the
// integration's credential. Mutation: pin @crewlethq/ui back to 0.89.1 and the
// field reads "off" with no password-manager opt-out.
test("a credential field refuses every saved login", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "GitLab",
          tool: {
            ...tool,
            key: "gitlab",
            requirements: [
              req({
                field: "api_token",
                label: "Provisioner token",
                kind: "secret",
                connect: true,
                secret_name: "GITLAB_ADMIN_TOKEN",
                config_path: "integrations.gitlab.provisioning.admin_token",
              }),
            ],
          },
        },
      ]}
      title="GitLab"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const field = screen.getByLabelText(/Provisioner token/);
  expect(field.getAttribute("type")).toBe("password");
  expect(field.getAttribute("autocomplete")).toBe("new-password");
  expect(field.hasAttribute("data-1p-ignore")).toBe(true);
  expect(field.getAttribute("data-lpignore")).toBe("true");
});

// A VALUE THE ENGINE WILL NOT STORE AS TYPED IS SAID BESIDE ITS FIELD, in the
// engine's words: a line break pasted into a token is invisible in the box,
// and a banner over the form names no field. Mutation: drop invalid_input from
// the located refusals and the sentence lands in the banner.
test("an invalid_input refusal is shown against the field its path names", async () => {
  const detail = "The token holds a line break. Paste only the token's value.";
  stubFetch(() =>
    engineJson(
      {
        error: "invalid_input",
        detail,
        field: "api_token",
        path: "integrations.gitlab.provisioning.admin_token",
      },
      400,
    ),
  );
  render(
    <SetupForm
      sections={[
        {
          name: "GitLab",
          tool: {
            ...tool,
            key: "gitlab",
            requirements: [
              req({
                field: "api_token",
                label: "Provisioner token",
                kind: "secret",
                connect: true,
                secret_name: "GITLAB_ADMIN_TOKEN",
                config_path: "integrations.gitlab.provisioning.admin_token",
              }),
            ],
          },
        },
      ]}
      title="GitLab"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const field = screen.getByLabelText(/Provisioner token/);
  fireEvent.change(field, { target: { value: "cfat_example_value" } });
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  const said = await screen.findByText(detail);
  const describedBy = (field.getAttribute("aria-describedby") ?? "").split(" ");
  expect(describedBy).toContain(said.closest("[id]")!.id);
  expect(screen.queryByRole("alert", { name: detail })).toBeNull();
});

// A SAVE SOMETHING IN FRONT OF THE ENGINE ANSWERED names no field and refuses
// nothing ([RestError.unanswered]): the banner says who answered, and no line
// lands under a field. Mutation: read the body before asking whose answer it
// is, and the gateway's sentence is placed under the token as the engine's.
test("a save a gateway answered says who answered and places nothing under a field", async () => {
  const detail = "The token holds a line break. Paste only the token's value.";
  stubFetch(
    () =>
      new Response(
        JSON.stringify({
          error: "invalid_input",
          detail,
          path: "integrations.gitlab.provisioning.admin_token",
        }),
        { status: 400 },
      ),
  );
  render(
    <SetupForm
      sections={[
        {
          name: "GitLab",
          tool: {
            ...tool,
            key: "gitlab",
            requirements: [
              req({
                field: "api_token",
                label: "Provisioner token",
                kind: "secret",
                connect: true,
                secret_name: "GITLAB_ADMIN_TOKEN",
                config_path: "integrations.gitlab.provisioning.admin_token",
              }),
            ],
          },
        },
      ]}
      title="GitLab"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText(/Provisioner token/), {
    target: { value: "cfat_example_value" },
  });
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  expect((await screen.findByRole("alert")).textContent).toBe(
    "Something in front of the engine answered 400.",
  );
  expect(screen.queryByText(detail)).toBeNull();
});

// A SAVE THAT THE APP REFUSED SAYS WHERE IT IS PUT RIGHT with the button a finding has, and the
// next refusal, of something else, takes it away. Mutations: leave the address out of the banner;
// keep it as the next save begins.
test("a save the app refused has a button to where it is put right", async () => {
  const keys = "https://pager.example.com/keys";
  let raced = false;
  stubFetch(() =>
    raced
      ? engineJson({ error: "revision_advanced" }, 409)
      : engineJson(
          {
            error: "invalid_input",
            field: "token",
            detail: "Pager does not work with this. It is a person's. Paste a robot's.",
            action_url: keys,
          },
          400,
        ),
  );
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [req({ field: "token", label: "Token", kind: "secret", connect: true })],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText(/^Token/), { target: { value: "a-persons-token" } });
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  const banner = await screen.findByRole("alert");
  expect(banner.textContent).toContain("It is a person's. Paste a robot's.");
  expect(banner.textContent).not.toContain(keys);
  const link = within(banner).getByRole("link", { name: /^Fix on Pager/ });
  expect(link.getAttribute("href")).toBe(keys);

  raced = true;
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  await screen.findByText(/changed while this was open/);
  expect(screen.queryByRole("link", { name: /^Fix on Pager/ })).toBeNull();
});

// THE FORM SAYS WHAT CONNECTING DOES BEFORE IT ASKS FOR ANYTHING.
//
// A form that opens with a credential field asks for a secret before saying
// what it is for. The sentence comes from the engine, with the app whose
// requirements it introduces, because this screen knows nothing about any
// app, the same rule every label and help line here already follows.
test("the form opens with the engine's own summary", () => {
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: { ...tool, summary: "Pager sends firing monitors." } }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByText("Pager sends firing monitors.")).toBeTruthy();
});

// ONE FORM, CONNECT FIELDS FIRST.
//
// The connect form and the settings form are the same form, because two
// forms behind one form made an app's settings a screen its operator had
// never seen. What the split was protecting is the ORDER: asking which seat
// an alert wakes while somebody is pasting an API key asks the second
// question before the first is answered, and ordering answers that without
// putting the routing fields somewhere a person cannot reach them.
test("the connect form leads with the fields that establish the connection", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            configured: false,
            requirements: [
              // DECLARED OUT OF ORDER on purpose: the form's grouping is its
              // own, not a property of how an app happened to list them.
              req({ field: "route_to", label: "Fallback seat", kind: "handle" }),
              req({ field: "site", label: "Pager region", kind: "choice", connect: true }),
              req({ field: "handle_tag", label: "Owner tag key", kind: "text" }),
              req({ field: "api_key", label: "API key", kind: "secret", connect: true }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );

  // Everything is here, which is the whole change: none of it is reachable
  // anywhere else.
  for (const label of ["Pager region", "API key", "Fallback seat", "Owner tag key"]) {
    expect(screen.getByText(label)).toBeTruthy();
  }

  // And the connect fields lead, in the order the app declared them.
  const labels = [...document.querySelectorAll("label")].map((l) => l.textContent);
  expect(labels).toEqual(["Pager region", "API key", "Fallback seat", "Owner tag key"]);
});

// THE SAME FORM EITHER WAY. A connected app's settings must not be a screen
// its operator has never seen: same fields, same order, same labels, with
// only the title and the button naming which of the two things is happening.
test("connecting and managing render one identical form", () => {
  // EVERY STATE A FIELD CAN BE IN, on the configured side: a stored
  // credential, a stored mintable credential, a stored setting, a stored
  // choice. Each one of those was at some point what made the settings form
  // a different screen.
  const requirements = (present: boolean) => [
    req({
      field: "site",
      label: "Pager region",
      kind: "choice",
      connect: true,
      required: false,
      present,
      value: present ? "eu.pager.example.com" : undefined,
      // AND THE REGION'S OWN DEFAULT, which is what makes the two sides of
      // this test identical rather than one of them opening on a
      // placeholder: a connect form seeds the default, a settings form the
      // stored value, and with no default the first has nothing to show.
      default: "eu.pager.example.com",
      choices: [{ value: "eu.pager.example.com", label: "eu.pager.example.com" }],
    }),
    req({
      field: "api_key",
      label: "API key",
      kind: "secret",
      connect: true,
      secret_name: "PAGER_API_KEY",
      hint: [
        { text: "Create one on your " },
        { text: "API keys page", url: "https://example.com/keys" },
        { text: "." },
      ],
      present,
    }),
    req({
      field: "webhook_token",
      label: "Shared token",
      kind: "secret",
      mintable: true,
      secret_name: "PAGER_WEBHOOK_TOKEN",
      present,
    }),
    req({ field: "enabled", label: "Accept deliveries", kind: "toggle", present }),
    req({
      field: "route_to",
      label: "Fallback seat",
      kind: "handle",
      present,
      value: present ? "sre-lead" : undefined,
      // THE DEFAULT THE ENGINE DECLARES. Both picker kinds ship one
      // (TestEveryChoiceOpensOnAnAnswer pins it across every vendor), and
      // without it the connect side of this comparison opens on a "Choose
      // one" the settings side does not have, which is precisely the "the
      // settings form is a different screen" divergence this test exists to
      // catch. A fixture with no default describes a form that cannot exist.
      default: "none",
      choices: [
        { value: "none", label: "None: dismiss alerts nobody owns" },
        { value: "sre-lead", label: "SRE Lead (sre-lead)" },
      ],
    }),
  ];

  // THE WHOLE SUBTREE, character for character, not a list of labels and not
  // a list of controls. Both of those passed while the two forms visibly
  // differed: the labels matched while one had inputs and the other had
  // static text, and then the controls matched while the descriptions
  // differed. The only assertion that cannot be satisfied by a form that
  // looks different is the form itself.
  const formOf = (configured: boolean): string => {
    const view = render(
      <SetupForm
        sections={[
          {
            name: "Pager",
            tool: { ...tool, configured, requirements: requirements(configured) },
          },
        ]}
        title="Pager"
        onClose={() => {}}
        onDone={() => {}}
      />,
    );
    const form = view.baseElement.querySelector(".int-form");
    // Two things are allowed to differ, and only two. React mints an id per
    // rendered field, so a second render of the same form has different
    // ones. And a credential this company already holds shows the dots as
    // its PLACEHOLDER: the field, its label, its help and its required
    // mark are all the same, and what it SHOWS is the state the form is
    // reporting.
    //
    // A PICKER SHOWS ITS ANSWER AS TEXT, which is the same allowance in a
    // different place. Stripping `value=` used to cover every control here,
    // because a `<select>` carried its answer in an attribute; a listbox
    // carries it in the trigger's own words, so a form holding a stored seat
    // reads "SRE Lead (sre-lead)" where one connecting reads the placeholder.
    // That IS the state the form is reporting, and the claim is about the
    // fields rather than about the answers in them.
    const html = (form?.innerHTML ?? "")
      .replace(/\b(id|for|aria-describedby|value|placeholder)="[^"]*"/g, "")
      .replace(/(<span class="crewlet-select__label"[^>]*>)[^<]*/g, "$1")
      // The removals leave the gaps their attributes sat in.
      .replace(/\s+/g, " ");
    view.unmount();
    return html;
  };
  const connecting = formOf(false);
  const settings = formOf(true);
  expect(connecting.length).toBeGreaterThan(0);
  if (connecting !== settings) {
    const a = connecting.split("><");
    const b = settings.split("><");
    const diff = a
      .map((x, i) => (x === b[i] ? "" : `\n  connect : ${x}\n  settings: ${b[i]}`))
      .filter(Boolean);
    throw new Error("the two forms differ:" + diff.join(""));
  }
});

// THE FORM ASKS WHAT CONNECTS THE APP, AND FOLDS THE REST AWAY.
//
// The console asks three things to connect Pager. This engine also receives
// Pager's deliveries and routes its alerts, so it has four more fields the
// console has no equivalent for, and all seven in one column made connecting
// an app read as filling in a configuration file.
test("only the connect fields are open, the rest are folded away", () => {
  const { baseElement } = render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [
              req({ field: "site", label: "Pager region", kind: "choice", connect: true }),
              req({ field: "api_key", label: "API key", kind: "secret", connect: true }),
              req({
                field: "enabled",
                label: "Accept deliveries",
                kind: "toggle",
                required: false,
              }),
              req({ field: "route_to", label: "Fallback seat", kind: "handle", required: false }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );

  const more = baseElement.querySelector("details.int-form-more") as HTMLDetailsElement;
  expect(more).toBeTruthy();
  expect(more.open).toBe(false);

  // The connect fields are in the form itself, not behind the disclosure.
  for (const label of ["Pager region", "API key"]) {
    const field = screen.getByText(label).closest(".field");
    expect(more.contains(field)).toBe(false);
  }
  // And everything that configures what happens over the connection is.
  for (const label of ["Accept deliveries", "Fallback seat"]) {
    const field = screen.getByText(label).closest(".field");
    expect(more.contains(field)).toBe(true);
  }
});

// AN APP WITH NOTHING BUT CONNECT FIELDS HAS NO DISCLOSURE. A fold over
// nothing is a control that opens an empty box.
test("a form with one group folds nothing away", () => {
  const { baseElement } = render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [
              req({ field: "site", label: "Pager region", kind: "choice", connect: true }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(baseElement.querySelector("details.int-form-more")).toBeNull();
  expect(screen.getByText("Pager region")).toBeTruthy();
});

// A SETTINGS FORM OPENS ON WHAT IS ALREADY SET.
//
// It opened on nothing: a region and a fallback seat the document held both
// read "Choose one", so saving the form blanked whatever the operator had not
// retyped. A blank form over a live configuration is a data loss waiting for
// somebody to change one field.
test("a stored setting is what the form opens on", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({
                field: "route_to",
                label: "Fallback seat",
                kind: "handle",
                present: true,
                value: "sre-lead",
                // A handle field is a picker, and the engine fills it with
                // the company's roster.
                choices: [{ value: "sre-lead", label: "SRE Lead (sre-lead)" }],
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  // THE SEAT AS THE OPERATOR READS IT. The handle is still what gets sent;
  // what a picker shows is the name beside it, which is the whole reason the
  // field offers a roster rather than a text box.
  expect(showing(/Fallback seat/)).toContain("sre-lead");
});

// AND A CREDENTIAL LEFT ALONE IS NOT SENT.
//
// The input opens empty because the engine never sends a credential back, so
// an empty one has to mean "keep it" rather than "set it to nothing". This is
// what the Replace button used to buy, and it has to survive the button.
test("an untouched credential is not written", async () => {
  const spy = stubFetch(
    () => new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 }),
  );
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({ field: "api_key", label: "API key", kind: "secret", present: true }),
              req({
                field: "handle_tag",
                label: "Owner tag key",
                kind: "text",
                present: true,
                value: "crewlet",
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText(/Owner tag key/), { target: { value: "owner" } });
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  await eventually(() => expect(spy).toHaveBeenCalled());

  const body = JSON.parse(String(sent(spy)?.body)) as {
    values: Record<string, string>;
  };
  expect(body.values.handle_tag).toBe("owner");
  expect("api_key" in body.values).toBe(false);
});

// A PAUSED APP OPENS PAUSED, and an unconfigured one as the engine declares.
//
// The toggle was seeded "true" unconditionally, so opening the settings of a
// deliberately paused integration and saving anything else switched it back
// on. The two cases are different questions: nothing configured is a default,
// and something configured is a state to show.
test("the toggle opens on what the app is set to", () => {
  const enabled = req({ field: "enabled", label: "Accept deliveries", kind: "toggle" });
  const open = (configured: boolean, value: string, declared = "true") => {
    const view = render(
      <SetupForm
        sections={[
          {
            name: "Pager",
            tool: {
              ...tool,
              configured,
              requirements: [{ ...enabled, value, present: false, default: declared }],
            },
          },
        ]}
        title="Pager"
        onClose={() => {}}
        onDone={() => {}}
      />,
    );
    const got = showing(/Accept deliveries/);
    view.unmount();
    return got;
  };
  // Nothing configured: what the engine declares, whatever an unset block
  // reports.
  expect(open(false, "false")).toBe("On");
  expect(open(false, "false", "false")).toBe("Off");
  // Configured and paused: paused.
  expect(open(true, "false")).toBe("Off");
  expect(open(true, "true", "false")).toBe("On");
});

// NOTHING TO JUDGE IS NOT "UNCONFIGURED".
//
// every() is true of an empty list, so a tool whose setup read was refused
// arrived with no sections and called itself unconnected: the form opened
// titled "Connect X", with a Connect button, over an integration the card
// beside it was reporting Connected.
test("a form with no sections does not claim to be connecting", () => {
  render(<SetupForm sections={[]} title="Pager" onClose={() => {}} onDone={() => {}} />);
  expect(screen.queryByRole("button", { name: "Connect" })).toBeNull();
  expect(screen.getByRole("button", { name: "Save" })).toBeTruthy();
});

// AND A CONFIGURED APP SHOWS EVERY FIELD, which it now shares with an
// unconfigured one.
test("a configured app shows every field", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({ field: "site", label: "Pager region", kind: "choice", connect: true }),
              req({ field: "route_to", label: "Fallback seat", kind: "handle" }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByText("Pager region")).toBeTruthy();
  expect(screen.getByText("Fallback seat")).toBeTruthy();
});

// AN APP THAT DECLARES NONE shows all of them. Most apps' every field is part
// of connecting, and an empty form is worse than a long one.
test("an app with no connect fields declared shows the whole form", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            configured: false,
            requirements: [req({ field: "url", label: "Pager site", kind: "url" })],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByText("Pager site")).toBeTruthy();
});

// THE BUTTON SAYS WHAT PRESSING IT DOES. A form of connection fields under a
// button reading "Save" is the wrong promise; so is "Connect" over a form of
// settings for an app that is already connected.
test("the button reads Connect before there is a connection and Save after", () => {
  const { unmount } = render(
    <SetupForm
      sections={[{ name: "Pager", tool: { ...tool, configured: false } }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByRole("button", { name: "Connect" })).toBeTruthy();
  unmount();

  render(
    <SetupForm
      sections={[{ name: "Pager", tool: { ...tool, configured: true } }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByRole("button", { name: "Save" })).toBeTruthy();
});

// A DEFAULT IS OFFERED WHERE THERE IS NOTHING, and only there.
//
// Pager's region is US1 for most organizations, so "Choose one" makes
// everybody answer a question with an obvious answer. It is seeded into the
// FORM rather than assumed on the far side, so what is submitted is what was
// on screen.
test("a field with a default opens holding it", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            configured: false,
            requirements: [
              req({
                field: "site",
                label: "Pager region",
                kind: "choice",
                connect: true,
                default: "eu.pager.example.com",
                choices: [
                  { value: "eu.pager.example.com", label: "eu.pager.example.com" },
                  { value: "us.pager.example.com", label: "us.pager.example.com" },
                ],
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByRole("combobox").textContent).toBe("eu.pager.example.com");
});

// AND NOT OVER AN ANSWER THIS COMPANY ALREADY GAVE. Offering the common value
// on top of a working setting quietly proposes changing it.
test("a field this company has answered keeps its answer", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({
                field: "site",
                label: "Pager region",
                kind: "choice",
                connect: true,
                default: "eu.pager.example.com",
                present: true,
                choices: [
                  { value: "eu.pager.example.com", label: "eu.pager.example.com" },
                  { value: "us.pager.example.com", label: "us.pager.example.com" },
                ],
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  // Empty: the form sends only what was touched, so an untouched field
  // carrying a stored value must not arrive pre-filled with the default.
  // NOT the first option, and not a value: an untouched field shows the
  // placeholder, which is the one state that says "nobody has answered this".
  expect(screen.getByRole("combobox").textContent).not.toBe("eu.pager.example.com");
});

// The description quotes the value, so it has to follow the value. A tag key
// changed to `owner` left the example reading `crewlet:…`, describing the
// setting the operator had just replaced.
test("fillTemplate fills a placeholder from what the form holds", () => {
  const said = fillTemplate(
    'A monitor tagged "{handle_tag}:<seat handle>" wakes that seat.',
    () => "owner",
    () => undefined,
  );
  expect(said).toBe('A monitor tagged "owner:<seat handle>" wakes that seat.');
});

// A blank optional field is not an absent setting: the engine reads the
// default, so that is what the sentence has to quote.
test("fillTemplate falls back to the default a blank field is read as", () => {
  expect(
    fillTemplate(
      "tag {handle_tag}",
      () => "crewlet",
      () => req({ field: "handle_tag", example: "acme" }),
    ),
  ).toBe("tag crewlet");
});

// A SENTENCE NAMES WHAT IS STILL TO COME, never the place it leaves for it: the example the
// empty box shows, or what the field is called. Mutation: leave the place as it is written.
test("a field nobody has answered is said by its example, or by its name", () => {
  const fields = [
    req({ field: "prefix", label: "Username prefix", example: "acme" }),
    req({ field: "group", label: "Top-level group" }),
    req({ field: "id", label: "ID of the team" }),
  ];
  expect(
    fillTemplate(
      "{prefix}-ada in {group}, by {id}; {nothing}",
      () => "",
      (field) => fields.find((r) => r.field === field),
    ),
  ).toBe("acme-ada in the top-level group, by the ID of the team; {nothing}");
});

test("a place takes a digit in its name, and what a choice settles", () => {
  const resolve = (field: string, settled?: string) =>
    ({ key2: "k", "region.files": "eu-files" })[settled ? `${field}.${settled}` : field] ?? "";
  expect(fillTemplate("{key2} at {region.files}, {region.other}", resolve, () => undefined)).toBe(
    "k at eu-files, {region.other}",
  );
  expect(vendorLink("https://example.com/{region.files}/{key2}", resolve)).toBe(
    "https://example.com/eu-files/k",
  );
  expect(vendorLink("https://example.com/{region.other}", resolve)).toBe("");
});

// THE KIT'S BOX DRAWS THE SCHEME ITSELF, so an example that brings it read
// "https://https://". Mutation: show the example as the module wrote it.
test("an address's example is shown without the scheme its box draws", () => {
  const url = req({ field: "url", kind: "url", example: "https://acme.example.com" });
  expect(exampleIn(url)).toBe("acme.example.com");
  expect(exampleIn({ ...url, kind: "text" })).toBe("https://acme.example.com");
});

// ONLY THE SCHEME THE BOX DRAWS ITSELF is nobody's answer: one somebody types goes on
// under their hands, and other fields hold what they hold.
test("a box that holds only its own scheme holds nothing", () => {
  const url = req({ field: "url", kind: "url" });
  expect(answerIn(url, "https://")).toBe("");
  for (const held of ["http://", "https://a", "${SITE}", ""]) {
    expect(answerIn(url, held)).toBe(held);
  }
  expect(answerIn({ ...url, kind: "text" }, "https://")).toBe("https://");
});

test("fillTemplate passes text with no placeholder through unchanged", () => {
  expect(
    fillTemplate(
      "plain words",
      () => "x",
      () => undefined,
    ),
  ).toBe("plain words");
});

// A `{field}` reference follows the field it names, as the form holds it.
test("a link cites another field of the form", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [
              req({
                field: "org_id",
                label: "Organization id",
                kind: "id",
                present: true,
                value: "org-42",
              }),
              req({
                field: "url",
                label: "Pager site",
                kind: "url",
                hint: [
                  { text: "Find it under " },
                  { text: "App URLs", url: "https://admin.example.com/o/{org_id}/product-urls" },
                  { text: "." },
                ],
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const link = screen.getByText("App URLs") as HTMLAnchorElement;
  expect(link.href).toBe("https://admin.example.com/o/org-42/product-urls");
});

// AND STAYS UNLINKED UNTIL THERE IS ONE, which is the rule the organization
// id already set: a per-organization address with a hole in it opens the
// console's front door, somewhere a person then has to navigate out of.
//
// THE WORDS STAY. The name of the page is the useful half and is true
// whether or not this form can open it yet; dropping it left the sentence
// it ends ("Find the Pager site value under") stopping at nothing.
test("a link citing an unanswered field keeps its words and loses its anchor", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            key: "pager",
            requirements: [
              req({
                field: "url",
                label: "Pager site",
                kind: "url",
                hint: [
                  { text: "Find the Pager site value under " },
                  { text: "App URLs", url: "https://admin.example.com/o/{org_id}/product-urls" },
                  { text: "." },
                ],
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.queryByRole("link", { name: "App URLs" })).toBeNull();
  expect(screen.getByText(/Find the Pager site value under App URLs\./)).toBeTruthy();
});

// A CREDENTIAL'S REFERENCE IS NOT THE CREDENTIAL. The engine sends `${NAME}`
// back for a field pointing at the sealed store, and showing it is how an
// operator tells "this reads SHARED_TOKEN" from "type here to replace what is
// behind this field".
test("a secret pointing at the store opens naming the entry it reads", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({
                field: "webhook_token",
                label: "Shared token",
                kind: "secret",
                present: true,
                value: "${SHARED_TOKEN}",
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const input = screen.getByLabelText("Shared token") as HTMLInputElement;
  expect(input.value).toBe("${SHARED_TOKEN}");
  expect(input.value).not.toBe(HELD);
});

// AND THE DOTS SURVIVE FOR THE ONE CASE THAT HAS NO REFERENCE: a company that
// hand-wrote a literal into its config document. The engine sends no value
// there, correctly, and an empty box under a required label reads as an
// unanswered question on a form that is already complete.
test("a literal credential still shows only that it is held", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({ field: "webhook_token", label: "Shared token", kind: "secret", present: true }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const held = screen.getByLabelText("Shared token") as HTMLInputElement;
  expect(held.value).toBe("");
  expect(held.placeholder).toBe(HELD);
});

// TYPING INTO A HELD BOX SUBMITS EXACTLY WHAT WAS TYPED.
//
// The sentinel was the input's value and payloadFor recognised it by an
// exact string compare, so anything that left the box holding something
// else went to the engine whole (dots and all) and was sealed as the
// credential by name. Inserting at the caret without select-all is the
// ordinary way to do that.
test("typing after the dots submits only what was typed", async () => {
  let sent: Record<string, unknown> = {};
  const spy = stubFetch((_url, init) => {
    sent = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
    return new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 });
  });
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({ field: "webhook_token", label: "Shared token", kind: "secret", present: true }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const box = screen.getByLabelText("Shared token") as HTMLInputElement;
  // What an insert at the caret produces when the box is genuinely empty.
  fireEvent.change(box, { target: { value: "brand-new-token" } });
  fireEvent.click(screen.getByRole("button", { name: /save|connect/i }));
  await eventually(() => expect(spy).toHaveBeenCalled());

  const values = sent.values as Record<string, string>;
  expect(values.webhook_token).toBe("brand-new-token");
});

// THE TIP STANDS BY THE CREDENTIAL IT IS ABOUT: in the fold where the form's only one
// is, and nowhere where nobody types one to keep there. Mutation: ask what the app has
// rather than what is drawn.
test("the secrets recommendation is where the credential is", () => {
  const more = { field: "atlas_token", label: "Token for the map", kind: "secret" as const };
  const form = (token: Partial<SetupRequirement>, ...others: SetupRequirement[]) => (
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [
              req({ field: "team", label: "Team", connect: true }),
              req({ ...more, required: false, ...token }),
              ...others,
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />
  );
  const tip = () => screen.queryByText(/keep credentials in/);
  const { unmount } = render(form({}));
  expect(tip()?.closest("details")?.textContent).toContain("Token for the map");
  unmount();

  // Once, over the button, where there is one up front and one in the fold.
  const second = req({ field: "key", label: "Second key", kind: "secret", required: false });
  const upFront = render(form({ connect: true }, second));
  expect(tip()).toBeTruthy();
  expect(tip()?.closest("details")).toBeNull();
  upFront.unmount();

  for (const unseen of [
    { asked_when: { field: "team", in: ["core"] } },
    { connect: true, sealed_only: true },
    { connect: true, mintable: true, public: { text: "ssh-ed25519 AAAA", language: "text" } },
  ]) {
    const { unmount: off } = render(form(unseen));
    expect(tip()).toBeNull();
    off();
  }
});

// The recommendation is an alternative to what the form asked for, so it is
// shown only where there is a credential to keep somewhere.
test("the secrets recommendation appears only on a form with a credential", () => {
  const { unmount } = render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [req({ field: "route_to", label: "Fallback seat", kind: "handle" })],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.queryByText(/keep credentials in/)).toBeNull();
  unmount();

  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [req({ field: "webhook_token", label: "Shared token", kind: "secret" })],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  // The one line a reader skims, and no reasoning hidden behind a hover.
  expect(screen.getByText(/keep credentials in/)).toBeTruthy();
  expect(screen.queryByTitle(/Recommendation:/)).toBeNull();
  expect(screen.queryByText(/Recommendation:/)).toBeNull();
  // THE LINK IS NAMED WHAT THE PAGE IS CALLED, so a reader who follows it
  // lands on the heading they were told to look for.
  expect((screen.getByText("Secrets") as HTMLAnchorElement).getAttribute("href")).toBe(
    "#/settings/secrets",
  );
});

// A LINK IS BUILT OUT OF VALUES, and a reference is a name. Once the
// organization id lived in the sealed store, the API keys link was built out
// of the literal text `${ACME_ORG_ID}` and opened a console page for an
// organization of that name.
test("a link built from a referenced field uses what the reference reads", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Organization",
          tool: {
            ...tool,
            key: "pager",
            requirements: [
              req({
                field: "org_id",
                label: "Organization id",
                kind: "id",
                present: true,
                value: "${ACME_ORG_ID}",
                resolved_value: "org-42",
              }),
              req({
                field: "api_key",
                label: "API key",
                kind: "secret",
                hint: [
                  { text: "From your " },
                  { text: "API keys", url: "https://admin.example.com/o/{org_id}/api-keys" },
                  { text: "." },
                ],
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect((screen.getByText("API keys") as HTMLAnchorElement).href).toBe(
    "https://admin.example.com/o/org-42/api-keys",
  );
});

// AND A REFERENCE NAMING NOTHING DRAWS NO LINK, rather than an address with
// the name of a missing entry in its path.
test("a link built from an unresolved reference is not drawn", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Organization",
          tool: {
            ...tool,
            key: "pager",
            requirements: [
              req({
                field: "org_id",
                label: "Organization id",
                kind: "id",
                present: true,
                value: "${GONE}",
              }),
              req({
                field: "api_key",
                label: "API key",
                kind: "secret",
                hint: [
                  { text: "From your " },
                  { text: "API keys", url: "https://admin.example.com/o/{org_id}/api-keys" },
                  { text: "." },
                ],
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.queryByRole("link", { name: "API keys" })).toBeNull();
});

// ONE SAVE IS ONE WRITE, and only for what changed.
//
// seed() fills the form from what the engine reports, and payloadFor sent
// every value it found, so every configured section was submitted whether or
// not anybody touched it. Each POST is a revision and an epoch: nothing on
// the write path compares a submitted value against what is stored, and the
// activation advances unconditionally. Editing one agent's of three
// sections wrote three revisions.
test("only the section that changed is written", async () => {
  const writes: string[] = [];
  const spy = stubFetch((url, init) => {
    if (init?.method === "POST") writes.push(url);
    return new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 });
  });
  const own = (handle: string) => ({
    name: handle,
    seat: handle,
    tool: {
      ...tool,
      configured: true,
      requirements: [],
      // AN AGENT'S OWN QUESTIONS live on the agent rather than on the tool.
      seats: [
        {
          handle,
          satisfied: true,
          requirements: [
            req({
              field: "channel",
              label: "Channel",
              kind: "text",
              present: true,
              value: `#${handle}`,
            }),
          ],
        },
      ],
    },
  });
  render(
    <SetupForm
      sections={[own("ceo"), own("cto"), own("swe")]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );

  const boxes = screen.getAllByLabelText("Channel");
  expect(boxes).toHaveLength(3);
  const cto = boxes[1];
  if (!cto) throw new Error("the second seat has no field");
  fireEvent.change(cto, { target: { value: "#leadership" } });
  fireEvent.click(screen.getByRole("button", { name: /Save|Connect/ }));
  await eventually(() => expect(spy).toHaveBeenCalled());

  expect(writes).toHaveLength(1);
});

// AND NOTHING CHANGED IS NOTHING SUBMITTED, rather than three no-op
// revisions.
test("a save that changed nothing writes nothing", async () => {
  const spy = stubFetch(
    () => new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 }),
  );
  render(
    <SetupForm
      sections={[
        {
          name: "Forge",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({
                field: "url",
                label: "Instance",
                kind: "url",
                present: true,
                value: "https://forge.example.com",
              }),
            ],
          },
        },
      ]}
      title="Forge"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: /Save|Connect/ }));
  await eventually(() => expect(screen.getByText(/Nothing to submit/)).toBeTruthy());
  const posts = spy.mock.calls.filter(
    ([, init]) => (init as RequestInit | undefined)?.method === "POST",
  );
  expect(posts).toHaveLength(0);
});

// A SAVE SAYS IT SAVED. The title and the button branch on whether this is a
// connection or an edit, and the toast did not, so a form headed "Pager
// settings", submitted with a Save button, confirmed with "Pager
// connected".
test("saving a connected app does not say it connected", async () => {
  const spy = stubFetch(
    () => new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 }),
  );
  render(
    <ToastProvider>
      <SetupForm
        sections={[
          {
            name: "Pager",
            tool: {
              ...tool,
              configured: true,
              requirements: [
                // WITH A ROSTER, which this fixture did not have. The
                // gesture below used to be `fireEvent.change` on a picker
                // holding no options at all: it dirtied the form, which was
                // all the test needed, while reading as "the operator chose a
                // seat". Now it is that.
                req({
                  field: "route_to",
                  label: "Fallback seat",
                  kind: "handle",
                  present: true,
                  choices: [{ value: "sre-lead", label: "SRE Lead (sre-lead)" }],
                }),
              ],
            },
          },
        ]}
        title="Pager"
        onClose={() => {}}
        onDone={() => {}}
      />
    </ToastProvider>,
  );
  choose(screen.getByLabelText("Fallback seat"), /sre-lead/);
  fireEvent.click(screen.getByRole("button", { name: /Save|Connect/ }));
  await eventually(() => expect(spy).toHaveBeenCalled());

  // `getAllByText`, because uilet's toaster says it TWICE on purpose: once in
  // the visible message and once in the live region a screen reader hears. The
  // invariant is which sentence it is, not how many nodes carry it.
  await eventually(() =>
    expect(screen.getAllByText(/Pager settings saved/).length).toBeGreaterThan(0),
  );
  expect(screen.queryAllByText(/Pager connected/)).toHaveLength(0);
});

// A REFUSAL NEVER HIDES BEHIND THE FOLD.
//
// The disclosure is closed in both directions on purpose (a settings form
// that sprang open because a field inside it was unset would differ from the
// connect form), and it opens when a submission is refused for something
// inside it. That was true of exactly one error code. The ordinary refusal, a
// config validation listing the values it will not accept, went to the banner
// with the fold shut: a Pager operator read
// `integrations.pager.route_to required value missing` over a form with no
// such input on it, because the field is real, required, and behind "More
// settings" with nothing saying so.
test("a refusal opens the fold hiding the field it names", async () => {
  stubFetch(() =>
    engineJson(
      {
        error: "invalid_config",
        detail:
          "integrations.pager.route_to required value missing: name the " +
          "handle of the seat an alert should wake when no monitor tag " +
          "names an owner",
      },
      422,
    ),
  );
  const { baseElement } = render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [
              req({
                field: "site",
                label: "Pager region",
                kind: "choice",
                connect: true,
                required: false,
                config_path: "integrations.pager.site",
              }),
              req({
                field: "api_key",
                label: "API key",
                kind: "secret",
                connect: true,
                config_path: "integrations.pager.api_key",
              }),
              // FOLDED, because it declares no `connect`. Optional to the form
              // so the refusal comes from the engine. The config path is what
              // the refusal is joined on, so it has to be the one it sends.
              req({
                field: "route_to",
                label: "Fallback seat",
                kind: "handle",
                required: false,
                config_path: "integrations.pager.route_to",
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );

  const more = baseElement.querySelector("details.int-form-more") as HTMLDetailsElement;
  expect(more.open).toBe(false);

  // Something to submit, which is what an operator filling the connect fields
  // leaves behind: with nothing changed the form never reaches the engine.
  fireEvent.change(screen.getByLabelText(/API key/), { target: { value: "dd-api-key" } });
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  expect(await screen.findByText(/names an owner/)).toBeDefined();

  const after = baseElement.querySelector("details.int-form-more") as HTMLDetailsElement;
  expect(after.open).toBe(true);
  // AND THE FIELD IT NAMES IS THE ONE NOW REACHABLE.
  expect(after.contains(screen.getByText("Fallback seat").closest(".field"))).toBe(true);
});

// AND A REFUSAL ABOUT SOMETHING ON THE FORM LEAVES IT SHUT, or "open it
// whenever anything is refused" would be the settings form differing from the
// connect form again, by another route.
test("a refusal naming a visible field leaves the fold shut", async () => {
  stubFetch(() =>
    engineJson(
      {
        error: "invalid_config",
        detail: "integrations.pager.api_key required value missing: give a key",
      },
      422,
    ),
  );
  const { baseElement } = render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [
              req({
                field: "api_key",
                label: "API key",
                kind: "secret",
                connect: true,
                config_path: "integrations.pager.api_key",
              }),
              req({
                field: "route_to",
                label: "Fallback seat",
                kind: "handle",
                required: false,
                config_path: "integrations.pager.route_to",
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText(/API key/), { target: { value: "dd-api-key" } });
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  expect(await screen.findByText(/give a key/i)).toBeDefined();

  const more = baseElement.querySelector("details.int-form-more") as HTMLDetailsElement;
  expect(more.open).toBe(false);
});

// A FIELD REQUIRED BY AN ANSWER IS HIDDEN UNTIL THAT ANSWER IS GIVEN.
//
// An organization's token is the pair this exists for. Stated `required`
// it blocked a connect that needed nothing: a hand-minted personal access
// token demanded before anything worked. Stated optional it let the API store
// "cover every repository in the organization" with nothing able to register
// the hook, which is a company one apply later holding a demand it cannot
// meet.
const gated: SetupRequirement = {
  field: "token",
  label: "Organization token",
  kind: "secret",
  config_path: "integrations.harbor.token",
  required: true,
  present: false,
  asked_when: { field: "provisioning.org_webhook", in: ["true", "auto"] },
};

test("a gated field is hidden until one of its answers is chosen", () => {
  expect(shownField(gated, () => "false")).toBe(false);
  expect(shownField(gated, () => "true")).toBe(true);
  expect(shownField(gated, () => "auto")).toBe(true);
});

test("a gated field holds a save only while it is asked, and only if it is needed", () => {
  expect(neededField(gated, () => "false")).toBe(false);
  expect(neededField(gated, () => "true")).toBe(true);
  // AN ANSWER MAY ASK FOR SOMETHING THAT IS STILL OPTIONAL.
  expect(neededField({ ...gated, required: false }, () => "true")).toBe(false);
  // AND AN UNGATED FIELD ANSWERS TO `required` ALONE.
  expect(neededField({ ...gated, asked_when: undefined }, () => "")).toBe(true);
});

// AN UNGATED FIELD IS UNAFFECTED BY WHAT THE FORM HOLDS.
//
// The resolver is REQUIRED rather than optional, which is not a style choice:
// optional, it defaulted to "no answers, so the gate is shut", and one render
// site asked whether to draw a field without passing any, reading its own
// gate as closed while the list deciding the fold, a metre away, had the
// answers and said show it. The organization token never appeared, however
// the choice beside it was set. Required, every caller is a compile error
// until it says what the form holds.
test("an ungated field ignores the answers", () => {
  const plain = { ...gated, asked_when: undefined };
  expect(gateOpen(plain, () => "")).toBe(true);
  expect(shownField(plain, () => "")).toBe(true);
});

// A CHOICE'S SECOND LINE REACHES THE OPERATOR.
//
// The engine sends one per choice and it is routinely the ONLY thing telling
// two of them apart: a vendor offered as Cloud and as Data Center is
// distinguished as "Crewlet reads your sites and creates each agent's
// account" against "Self-hosted. Give each product's address and its own
// token." The form accepted that sentence and drew it nowhere, because a
// native `<option>` holds one line, so an operator chose between two
// deployments of the same vendor by their names alone.
test("a choice's hint is drawn beside it, not dropped", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            key: "pager",
            requirements: [
              req({
                field: "deployment",
                label: "Which Pager",
                kind: "choice",
                choices: [
                  {
                    value: "cloud",
                    label: "Cloud",
                    hint: "Crewlet reads your sites and creates each agent's account.",
                  },
                  {
                    value: "dc",
                    label: "Data Center",
                    hint: "Self-hosted. Give each product's address and its own token.",
                  },
                ],
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.click(screen.getByLabelText(/Which Pager/));
  const said = screen.getAllByRole("option").map((o) => o.textContent ?? "");
  expect(said.some((t) => t.includes("creates each agent's account"))).toBe(true);
  expect(said.some((t) => t.includes("Self-hosted"))).toBe(true);
});

// SELECTING THE ANSWER REVEALS THE FIELD THAT ANSWER NEEDS.
//
// The whole point of the gate, and the thing a unit test of the predicate
// cannot prove: the predicate said yes while the field stayed off screen.
test("choosing the gated answer reveals its field", () => {
  const coverage: SetupToolState = {
    ...tool,
    key: "harbor",
    configured: true,
    requirements: [
      {
        field: "provisioning.org_webhook",
        label: "Which Harbor activity should reach your agents",
        kind: "choice",
        config_path: "integrations.harbor.provisioning.org_webhook",
        required: false,
        present: true,
        value: "false",
        choices: [
          { value: "false", label: "Repositories where an agent's app is installed" },
          { value: "true", label: "Every repository in acme, including new ones" },
        ],
      },
      { ...gated },
    ],
  };
  render(
    <SetupForm
      sections={[{ name: "Harbor", tool: coverage }]}
      title="Harbor"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.queryByText("Organization token")).toBeNull();

  choose(screen.getByLabelText(/Which Harbor activity/), /Every repository in acme/);

  // VISIBLE, not merely present in the requirement list: a field revealed
  // into a collapsed fold is a field somebody still cannot see.
  const revealed = screen.queryByText("Organization token");
  expect(revealed).not.toBeNull();
  expect(revealed?.closest("details")?.open ?? true).toBe(true);
});

// NO PLACEHOLDER OVER AN ANSWER THAT EXISTS.
//
// "Choose one" was rendered unconditionally, so every dropdown on every
// integration form opened with a question mark above the value it was already
// showing. Every choice this product declares carries a default, so the empty
// option is never the truth on a form somebody has opened.
test("a dropdown holding an answer offers no placeholder", () => {
  const { baseElement } = render(
    <SetupForm
      sections={[{ name: "Pager", tool }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  for (const select of baseElement.querySelectorAll("select")) {
    expect(select.value).not.toBe("");
    const empty = [...select.options].filter((o) => o.value === "");
    expect(empty).toHaveLength(0);
  }
});

// AND A STORED ANSWER THE LIST NO LONGER OFFERS KEEPS ITS OWN OPTION.
//
// A form may narrow its choices (a code host's coverage question offers two of
// the three modes its config accepts), and a company already holding the
// dropped one must not open the form to find a different answer selected,
// and then save it. Without this the select matches nothing, and dropping the
// placeholder would silently show the first option instead.
test("a value the choices do not contain is shown as itself", () => {
  const narrowed: SetupToolState = {
    ...tool,
    key: "harbor",
    configured: true,
    requirements: [
      {
        field: "provisioning.org_webhook",
        label: "Which Harbor activity should reach your agents",
        kind: "choice",
        config_path: "x",
        required: false,
        present: true,
        value: "auto",
        choices: [
          { value: "false", label: "Repositories where an agent's app is installed" },
          { value: "true", label: "Every repository in acme, including new ones" },
        ],
      },
    ],
  };
  const { baseElement } = render(
    <SetupForm
      sections={[{ name: "Harbor", tool: narrowed }]}
      title="Harbor"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const picker = baseElement.querySelector(".crewlet-select__trigger");
  expect(picker?.textContent).toBe("auto");
});

// A GATED FIELD SAYS IT IS REQUIRED, AND SITS UNDER THE ANSWER THAT REVEALED
// IT.
//
// Required is the unmarked default on this form, which is right: most fields
// are required and marking them all is noise. A field that appeared because
// of an answer is the exception: its requiredness is news, and it is the one
// thing standing between that answer and its working.
test("a revealed field is marked required and follows its question", () => {
  const coverage: SetupToolState = {
    ...tool,
    key: "harbor",
    configured: true,
    requirements: [
      {
        field: "provisioning.org_webhook",
        label: "Which Harbor activity should reach your agents",
        kind: "choice",
        config_path: "x",
        required: false,
        present: true,
        value: "false",
        choices: [
          { value: "false", label: "Apps" },
          { value: "true", label: "Every repository" },
        ],
      },
      { ...gated },
    ],
  };
  const { baseElement } = render(
    <SetupForm
      sections={[{ name: "Harbor", tool: coverage }]}
      title="Harbor"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  choose(baseElement.querySelector(".crewlet-select__trigger") as HTMLElement, /Every repository/);

  const labels = [...baseElement.querySelectorAll("label")].map((l) => l.textContent ?? "");
  const token = labels.findIndex((t) => t.startsWith("Organization token"));
  const choice = labels.findIndex((t) => t.startsWith("Which Harbor activity"));
  expect(token).toBeGreaterThan(-1);
  expect(token).toBeGreaterThan(choice);
  expect(labels[token]).toContain("(required)");
  expect(labels[token]).not.toContain("(optional)");
});

// AN ANSWER GATED AWAY IS OFF THE BANNER'S COUNT: the banner counts what is
// still on the form. Mutation: count every marked field, and "One answer is
// not filled in yet." stays over a form with no field left to fill in.
test("a marked field gated away takes its count off the banner", async () => {
  stubFetch(() => new Response("{}", { status: 200 }));
  const coverage: SetupToolState = {
    ...tool,
    key: "harbor",
    configured: true,
    requirements: [
      {
        field: "provisioning.org_webhook",
        label: "Which Harbor activity should reach your agents",
        kind: "choice",
        config_path: "x",
        required: false,
        present: true,
        value: "false",
        choices: [
          { value: "false", label: "Apps" },
          { value: "true", label: "Every repository" },
        ],
      },
      { ...gated },
    ],
  };
  const { baseElement } = render(
    <SetupForm
      sections={[{ name: "Harbor", tool: coverage }]}
      title="Harbor"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const trigger = () => baseElement.querySelector(".crewlet-select__trigger") as HTMLElement;
  choose(trigger(), /Every repository/);
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  await eventually(() =>
    expect(screen.getByText("One answer is not filled in yet.")).toBeDefined(),
  );
  choose(trigger(), /Apps/);
  expect(baseElement.textContent).not.toContain("not filled in yet");
});

/*
 * A WRITE IN FLIGHT CANNOT BE CANCELLED.
 *
 * A connect is several writes in order (the credential sealed, the `${VAR}`
 * pointer merged into the company configuration, the epoch advanced), so a
 * form closed part-way leaves a company in a state nobody chose and, worse,
 * nobody saw: pointer-first refuses every delivery, value-only reaches no
 * running seat. So Cancel says why it cannot be pressed while the engine is
 * writing, and pressing it anyway closes nothing.
 *
 * TWO-SIDED, because the assertion is worthless on its own: a Cancel that
 * never closed would pass the busy half. So the same press is made before the
 * write starts, where it must close.
 */
test("a form mid-write refuses Cancel, and otherwise takes it", async () => {
  // A WRITE THAT NEVER SETTLES, so `busy` is still true when the press lands.
  // A resolved one races the assertion against the component's own cleanup.
  let writing = false;
  const spy = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    if (String(init?.method ?? "GET").toUpperCase() === "GET") {
      return Promise.resolve(new Response("[]", { status: 200 }));
    }
    writing = true;
    return new Promise<Response>(() => {});
  });
  Object.defineProperty(globalThis, "fetch", { writable: true, value: spy });

  const closed = vi.fn();
  render(
    <SetupForm
      sections={[{ name: "Pager", tool }]}
      title="Pager"
      onClose={closed}
      onDone={() => {}}
    />,
  );
  const cancel = () => screen.getByRole("button", { name: "Cancel" });

  // THE CONTROL. Nothing is in flight, so Cancel closes.
  expect(cancel().getAttribute("aria-disabled")).not.toBe("true");
  fireEvent.click(cancel());
  expect(closed).toHaveBeenCalledTimes(1);

  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  await eventually(() => expect(writing).toBe(true));

  // AND NOW IT DOES NOT, and says why rather than just going grey.
  expect(cancel().getAttribute("aria-disabled")).toBe("true");
  expect(screen.getByText(STILL_WORKING)).toBeTruthy();
  fireEvent.click(cancel());
  expect(closed).toHaveBeenCalledTimes(1);
});

// ROTATE TOKEN OPENS THE SAME FORM, SAID DIFFERENTLY.
//
// The tile's Rotate token is the answer to a `credential_expiring` or
// `credential_rejected` finding, and the fields it needs are the ones the
// settings form already has. Narrowing to one finding is a decision this
// form reversed (see `fieldsFor`). What a rotation changes is the WORDS: the
// title names the gesture and the engine's reason is said first, beside the
// one thing to do, because a credential box that opens empty over a held
// value looks like one that holds nothing.
test("a rotation names itself and says why, over the same fields", () => {
  stubFetch(() => new Response(JSON.stringify({ secrets: [] }), { status: 200 }));
  const held: SetupToolState = {
    ...tool,
    configured: true,
    enabled: true,
    satisfied: true,
    requirements: tool.requirements.map((r) => ({ ...r, present: true, resolved: true })),
  };
  const reason = "The Pager application key was refused by Pager.";
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: held }]}
      title="Pager"
      rotate={reason}
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByRole("form", { name: "Replace the Pager key" })).toBeTruthy();
  expect(screen.getByText(reason)).toBeTruthy();
  expect(
    screen.getByText("Create a new token in Pager, paste it here and save. No restart needed."),
  ).toBeTruthy();
  // THE SAME FIELDS as the settings form: nothing is filtered away.
  expect(screen.getByLabelText(/Fallback seat/)).toBeTruthy();
  cleanup();

  // AND A TOOL NOTHING HAS CONFIGURED HAS NOTHING TO ROTATE: the form is
  // the connect form whatever asked for it.
  render(
    <SetupForm
      sections={[{ name: "Pager", tool }]}
      title="Pager"
      rotate={reason}
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByRole("form", { name: "Connect Pager" })).toBeTruthy();
  expect(screen.queryByText(reason)).toBeNull();
});

/**
 * A tool with one checkable key and the site it is checked against.
 *
 * NOTHING ELSE ON IT, so a check's body can be asserted whole: the shared
 * fixture seeds a toggle and a default seat, and both would ride in the
 * `values` beside the key.
 */
const checkable: SetupToolState = {
  ...tool,
  requirements: [
    req({ field: "site", label: "Pager site", config_path: "integrations.pager.site" }),
    req({
      field: "api_key",
      label: "API key",
      kind: "secret",
      checkable: true,
      connect: true,
      config_path: "integrations.pager.api_key",
    }),
  ],
};

/**
 * Answer the form's reads, and a check with `verdict`, recording each check.
 */
function stubCheck(verdict: SetupVerdict): {
  checks: { path: string; body: unknown }[];
} {
  const checks: { path: string; body: unknown }[] = [];
  stubFetch((path, init) => {
    if (String(init?.method ?? "GET").toUpperCase() === "GET") {
      return new Response("[]", { status: 200 });
    }
    checks.push({ path, body: JSON.parse(String(init?.body ?? "{}")) });
    return new Response(JSON.stringify(verdict), { status: 200 });
  });
  return { checks };
}

// A CHECK ASKS ABOUT THE BOX, WITH WHAT THE FORM NAMES BESIDE IT. A key is
// checked against the site or region the form names, so the other typed
// values travel with it, and nothing is stored: the check is its own route,
// never the setup write.
test("a key check posts the typed value and the form's other values, and shows the verdict", async () => {
  const { checks } = stubCheck({ outcome: "works", summary: "Pager accepted the key." });
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: checkable }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText("Pager site"), {
    target: { value: "us.pager.example.com" },
  });
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: " dd-key-1 " } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));

  const verdict = await screen.findByText("Pager accepted the key.");
  expect(checks).toEqual([
    {
      path: "/setup/integrations/pager/verify",
      body: { field: "api_key", value: "dd-key-1", values: { site: "us.pager.example.com" } },
    },
  ]);
  expect(
    verdict.closest(".crewlet-status")?.querySelector(".crewlet-status-dot--success"),
  ).toBeTruthy();
  // THE WHOLE SENTENCE, wrapped: a verdict's remedy is at its end.
  expect(verdict.closest(".crewlet-status")?.classList.contains("crewlet-status--wrap")).toBe(true);
});

// ONE TEST, WHATEVER IS CHOSEN: under the answer that asks for no key it is the
// connection's, waits for nothing that is not asked for, and gives way to the key's.
test("an answer that asks for no key has a test of its own", async () => {
  const { checks } = stubCheck({ outcome: "works", summary: "Harbor has it." });
  const at = (field: string) => ({ field, config_path: `integrations.harbor.${field}` });
  const reach = { field: "reach", in: ["whole"] };
  const harbor: SetupToolState = {
    ...tool,
    key: "harbor",
    requirements: [
      req({ ...at("org"), label: "Organization", connect: true }),
      req({
        ...at("reach"),
        label: "What reaches your agents",
        kind: "choice",
        connect: true,
        required: false,
        default: "apps",
        choices: [
          { value: "apps", label: "Each app's own" },
          { value: "whole", label: "Everything" },
        ],
        checkable: true,
        check_when: { field: "reach", in: ["apps"] },
        check_with: ["org", "token"],
      }),
      req({
        ...at("token"),
        label: "Organization token",
        kind: "secret",
        connect: true,
        asked_when: reach,
        checkable: true,
        check_with: ["org", "reach"],
      }),
    ],
  };
  render(
    <SetupForm
      sections={[{ name: "Harbor", tool: harbor }]}
      title="Harbor"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const tests = () => screen.getAllByRole("button", { name: /^Test/ }).map((b) => b.textContent);
  expect(tests()).toEqual(["Test connection"]);
  fireEvent.change(screen.getByLabelText("Organization"), { target: { value: "acme" } });
  fireEvent.click(screen.getByRole("button", { name: "Test connection" }));
  await screen.findByText("Harbor has it.");
  expect(checks).toEqual([
    {
      path: "/setup/integrations/harbor/verify",
      body: { field: "reach", value: "apps", values: { org: "acme" } },
    },
  ]);

  choose(screen.getByLabelText(/What reaches your agents/), /Everything/);
  expect(tests()).toEqual(["Test keys"]);
});

// AN AGENT'S KEY IS CHECKED AS THAT AGENT'S: its own form's credential belongs
// to one agent, so the engine has to be told which one to read the rest from.
test("a key check in an agent's own form names the seat", async () => {
  const { checks } = stubCheck({ outcome: "works", summary: "Pager accepted the key." });
  const token = req({ field: "token", label: "Token", kind: "secret", checkable: true });
  const pager: SetupToolState = {
    ...tool,
    requirements: [],
    seats: [{ handle: "sre-lead", name: "SRE Lead", satisfied: false, requirements: [token] }],
  };
  render(
    <SetupForm
      sections={[{ name: "SRE Lead", tool: pager, seat: "sre-lead" }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText("Token"), { target: { value: "key-1" } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));
  await screen.findByText("Pager accepted the key.");
  expect(checks).toEqual([
    {
      path: "/setup/integrations/pager/verify",
      body: { field: "token", value: "key-1", seat: "sre-lead" },
    },
  ]);
});

// A REFUSAL IS NEVER DRAWN AS SUCCESS. The engine's own sentence says what the
// app said, and its tone has to say it too, or a refused key reads as a green
// light to a reader who skims.
test("a refused key shows the app's reason in the danger tone", async () => {
  stubCheck({
    outcome: "refused",
    summary: "Pager refused the key.",
    facts: [{ label: "Pager said", value: "403 Forbidden" }],
  });
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: checkable }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "dd-bad" } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));

  const verdict = await screen.findByText("Pager refused the key.");
  const status = verdict.closest(".crewlet-status");
  expect(status?.querySelector(".crewlet-status-dot--danger")).toBeTruthy();
  expect(status?.querySelector(".crewlet-status-dot--success")).toBeNull();
});

// A CHECK THE ENGINE TURNED AWAY DID NOT RUN, which is not the app refusing
// the key: the reason is shown, in no verdict's tone. Mutation: read every
// failed request as `refused` and the danger dot comes back.
test("a check the engine turns away says why and claims no verdict", async () => {
  stubFetch((_path, init) =>
    String(init?.method ?? "GET").toUpperCase() === "GET"
      ? new Response("[]", { status: 200 })
      : engineJson(
          {
            error: "invalid_input",
            detail: "There is no secret DD_KEY.",
            hint: "store it first, or type the value itself",
          },
          400,
        ),
  );
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: checkable }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "${DD_KEY}" } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));

  const said = await screen.findByText(/There is no secret DD_KEY\./);
  const status = said.closest(".crewlet-status");
  expect(status?.querySelector(".crewlet-status-dot--danger")).toBeNull();
  expect(status?.querySelector(".crewlet-status-dot--success")).toBeNull();
  // WHAT TO DO IS ITS OWN ACTION, where the hint used to be dropped.
  expect(screen.getByText("Store it first, or type the value itself.")).toBeTruthy();
});

// A VALUE REFUSED FOR ITS SHAPE IS MARKED UNDER ITS FIELD, by a Test as by a save, so that
// pressing both does not say it twice. Mutation: draw the Test's as its result.
test("a value the engine won't take is marked at its field once, whichever button was pressed", async () => {
  const detail = "API key has to be 32 characters.";
  stubFetch((_path, init) =>
    String(init?.method ?? "GET").toUpperCase() === "GET"
      ? new Response("[]", { status: 200 })
      : engineJson(
          { error: "invalid_input", detail, field: "api_key", path: "integrations.pager.api_key" },
          400,
        ),
  );
  renderCheckable();
  const box = screen.getByLabelText("API key");
  expect((await screen.findByText(detail)).closest(".int-setup-tested")).toBeNull();
  expect(box.getAttribute("aria-invalid")).toBe("true");
  expect(document.querySelector(".int-setup-tested .crewlet-status")).toBeNull();

  fireEvent.change(box, { target: { value: "dd-key-2" } });
  expect(screen.queryByText(detail)).toBeNull();
  fireEvent.change(screen.getByLabelText("Pager site"), { target: { value: "us.example.com" } });
  fireEvent.click(screen.getByRole("button", { name: "Connect" }));
  await screen.findByText(detail);
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));
  await settled();
  expect(screen.getAllByText(detail)).toHaveLength(1);
});

// WHAT A SAVE SAYS OF A KEY STANDS IN PLACE OF WHAT A TEST SAID OF IT, and the other way
// round: a key put right at the app between the two would be refused and accepted at once.
// Mutations: leave the Test's answer where a save refuses the key, and it stands twice;
// leave the save's where a Test is pressed, and it stands beside the green one.
test("a key refused by a save and by a Test is said once, by whichever was last", async () => {
  const summary = "Its account has the level Developer, and this turns SRE on at Viewer.";
  const action = "Give its account the level Viewer at Pager.";
  let right = false;
  stubFetch((path, init) => {
    if (String(init?.method ?? "GET").toUpperCase() === "GET") {
      return new Response("[]", { status: 200 });
    }
    if (path.endsWith("/verify")) {
      return right
        ? engineJson({ outcome: "works", summary: "Pager accepted the key." }, 200)
        : engineJson({ outcome: "refused", summary, warnings: [{ action }] }, 200);
    }
    return engineJson(
      {
        error: "invalid_input",
        detail: `${summary} ${action}`,
        field: "api_key",
        action_url: "https://pager.example.com/people",
      },
      400,
    );
  });
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: checkable }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const said = () => document.body.textContent!.split(summary).length - 1;
  fireEvent.change(screen.getByLabelText("Pager site"), { target: { value: "us.example.com" } });
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "dd-key-1" } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));
  await screen.findByText(summary);

  fireEvent.click(screen.getByRole("button", { name: /^(Connect|Save)/ }));
  await screen.findByRole("link", { name: /Fix on Pager/ });
  expect(said()).toBe(1);
  expect(document.querySelector(".int-setup-tested")).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: "Test key" }));
  await screen.findByText(summary);
  expect(said()).toBe(1);
  expect(screen.queryByRole("link", { name: /Fix on Pager/ })).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: /^(Connect|Save)/ }));
  await screen.findByRole("link", { name: /Fix on Pager/ });
  right = true;
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));
  await screen.findByText("Pager accepted the key.");
  expect(said()).toBe(0);
});

// A CHECK SOMETHING IN FRONT OF THE ENGINE ANSWERED did not run either, and
// says who answered ([RestError.unanswered]), never the gateway's sentence as
// the engine's or its hint as what to do. Mutation: word it from the body
// alone, as the check did, and the gateway's sentence and hint are drawn.
test("a check a gateway answered says who answered and claims no verdict", async () => {
  stubFetch((_path, init) =>
    String(init?.method ?? "GET").toUpperCase() === "GET"
      ? new Response("[]", { status: 200 })
      : new Response(
          JSON.stringify({
            error: "invalid_input",
            detail: "There is no secret DD_KEY.",
            hint: "store it first, or type the value itself",
          }),
          { status: 400 },
        ),
  );
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: checkable }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "${DD_KEY}" } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));

  const said = await screen.findByText("Something in front of the engine answered 400.");
  expect(said.closest(".crewlet-status")?.querySelector(".crewlet-status-dot--danger")).toBeNull();
  expect(screen.queryByText(/There is no secret|Store it first/)).toBeNull();
});

// A VERDICT IS ABOUT THE VALUE IT CHECKED. Typing over the key makes the
// verdict one about a value no longer in the box, so it goes.
test("editing a checked key clears its verdict", async () => {
  stubCheck({ outcome: "works", summary: "Pager accepted the key." });
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: checkable }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const box = screen.getByLabelText("API key");
  fireEvent.change(box, { target: { value: "dd-key-1" } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));
  await screen.findByText("Pager accepted the key.");

  fireEvent.change(box, { target: { value: "dd-key-12" } });
  expect(screen.queryByText("Pager accepted the key.")).toBeNull();
});

// NO TEST THE ENGINE WOULD HAVE TO FAKE. A credential the engine cannot check
// without acting on it is not marked checkable, and the form offers nothing.
test("a requirement that is not checkable has no key check", () => {
  stubCheck({ outcome: "works", summary: "unused" });
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...checkable,
            requirements: checkable.requirements.map((r) => ({ ...r, checkable: false })),
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByLabelText("API key")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Test key" })).toBeNull();
});

// WHEN THE APP PROVES IT, SAID WHERE THE KEY IS TYPED. A credential that
// cannot be checked ahead carries the engine's sentence on when it will be,
// and it belongs in the field's own help rather than nowhere.
test("a requirement's check note is said after its More", () => {
  stubCheck({ outcome: "works", summary: "unused" });
  const note = "Pager proves it with the first event it sends.";
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...checkable,
            requirements: checkable.requirements.map((r) =>
              r.field === "api_key"
                ? {
                    ...r,
                    checkable: false,
                    hint: [{ text: "Paste the key." }],
                    more: [{ text: "It is kept sealed." }],
                    check_note: note,
                  }
                : r,
            ),
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const hint = screen.getByText(/Paste the key\./);
  // THE HINT IS ONE LINE: what a person may want once waits behind More.
  expect(hint.textContent).not.toContain(note);
  const help = hint.closest(".int-help")!;
  fireEvent.click(within(help as HTMLElement).getByRole("button", { name: "More" }));
  expect(help.textContent).toContain(`It is kept sealed. ${note}`);
});

// THE WALL OF TEXT STAYS GONE: one line with its link in place, the rest
// behind More. Mutation: render More beside the hint.
test("a field draws one line, with its link in it and the rest behind More", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "GitLab",
          tool: {
            ...tool,
            requirements: [
              req({
                field: "api_token",
                label: "Provisioner token",
                kind: "secret",
                connect: true,
                secret_name: "GITLAB_ADMIN_TOKEN",
                hint: [
                  { text: "An API key that can create keys, from your " },
                  {
                    text: "IAM API keys page",
                    url: "https://console.example.com/api-keys",
                  },
                  { text: "." },
                ],
                more: [
                  {
                    text: "Permission sets: IAMApplicationManager and IAMPolicyManager.",
                  },
                ],
              }),
            ],
          },
        },
      ]}
      title="GitLab"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const line = screen.getByText(/that can create keys, from your/);
  expect(line.querySelectorAll("br")).toHaveLength(0);
  expect(line.textContent?.replace("\u2060", "")).toBe(
    "An API key that can create keys, from your IAM API keys page (opens in a new tab).",
  );
  within(line).getByRole("link", { name: /^IAM API keys page/ });
  const help = line.closest(".int-help") as HTMLElement;
  fireEvent.click(within(help).getByRole("button", { name: "More" }));
  expect(help.textContent).toContain("Permission sets: IAMApplicationManager");
});

/** A tool whose form carries Setup steps: three of them, with a link and a UI name. */
function stepsTool(configured: boolean, finished = configured): SetupToolState {
  return {
    ...tool,
    key: "gitlab",
    configured,
    satisfied: finished,
    agents_waiting: [],
    prepare: [
      {
        id: "step-1",
        text: [
          { text: "Create an application on your " },
          { text: "IAM applications page", url: "https://console.example.com/applications" },
          { text: "." },
        ],
        done: false,
      },
      {
        id: "step-2",
        text: [{ text: "Attach the policy " }, { ui: ["ProjectReadOnly"] }, { text: " to it." }],
        done: false,
      },
      { id: "step-3", text: [{ text: "Paste the keys here and test them." }], done: false },
    ],
    requirements: [
      req({
        field: "access_key",
        label: "Access key",
        kind: "id",
        connect: true,
        hint: [{ text: "The application's access key." }],
      }),
    ],
  };
}

function stepsForm(
  configured: boolean,
  extra: Partial<Parameters<typeof SetupForm>[0]> = {},
  finished = configured,
) {
  return (
    <SetupForm
      sections={[{ name: "GitLab", tool: stepsTool(configured, finished) }]}
      title="GitLab"
      onClose={() => {}}
      onDone={() => {}}
      {...extra}
    />
  );
}

/** The steps' words as a person reads them, one entry per numbered step. */
function stepTexts(within_: HTMLElement): (string | null)[] {
  return within(within_)
    .getAllByRole("listitem")
    .map((item) => item.textContent?.replace("\u2060", "") ?? null);
}

const STEP_TEXTS = [
  "Create an application on your IAM applications page (opens in a new tab).",
  "Attach the policy ProjectReadOnly to it.",
  "Paste the keys here and test them.",
];

// OPEN WHILE CONNECTING, beside the form in its own landmark, numbered with
// links and UI names, taking no focus. Mutation: default it to put away.
test("the Setup steps stand open beside a form that is connecting", () => {
  render(stepsForm(false));
  const aside = screen.getByRole("complementary", { name: "Setup steps" });
  expect(stepTexts(aside)).toEqual(STEP_TEXTS);
  expect(
    within(aside)
      .getByRole("link", { name: /^IAM applications page/ })
      .getAttribute("href"),
  ).toBe("https://console.example.com/applications");
  expect(within(aside).getByText("ProjectReadOnly").closest(".crewlet-vendor-ui")).toBeTruthy();
  expect(aside.contains(document.activeElement)).toBe(false);
  // THE NARROW PANE'S BUTTON IS NOT DRAWN where the column stands.
  expect(screen.queryByRole("button", { name: "Setup steps" })).toBeNull();
});

// STILL OPEN HALF SET UP: saved, with a box the steps fill still empty, the
// person is mid-way through them. Mutation: open them only while connecting.
test("the Setup steps stand open beside a form saved but not finished", () => {
  render(stepsForm(true, {}, false));
  const aside = screen.getByRole("complementary", { name: "Setup steps" });
  expect(stepTexts(aside)).toEqual(STEP_TEXTS);
});

// PUT AWAY ONCE FINISHED, one press from open, focus going into the box.
// Mutation: open it whatever the state.
test("the Setup steps are put away on a finished form, one press from open", async () => {
  render(stepsForm(true));
  const aside = screen.getByRole("complementary", { name: "Setup steps" });
  expect(within(aside).queryAllByRole("listitem")).toHaveLength(0);
  const toggle = within(aside).getByRole("button", { name: "Setup steps" });
  expect(toggle.getAttribute("aria-expanded")).toBe("false");
  fireEvent.click(toggle);
  expect(stepTexts(aside)).toEqual(STEP_TEXTS);
  await eventually(() =>
    expect(document.activeElement).toBe(
      within(aside).getByRole("button", { name: "Close Setup steps" }),
    ),
  );
});

// PUT AWAY FROM INSIDE, focus goes back to the button that reopens it: by the
// close button in the box's corner, and by Escape anywhere in it. Mutation:
// drop the focus hand-back and focus falls to the page body.
test("closing the Setup steps or pressing Escape in them hands focus to the toggle", async () => {
  render(stepsForm(false));
  const aside = screen.getByRole("complementary", { name: "Setup steps" });
  const close = within(aside).getByRole("button", { name: "Close Setup steps" });
  close.focus();
  fireEvent.click(close);
  const toggle = within(aside).getByRole("button", { name: "Setup steps" });
  await eventually(() => expect(document.activeElement).toBe(toggle));

  fireEvent.click(toggle);
  const link = await within(aside).findByRole("link", { name: /^IAM applications page/ });
  link.focus();
  fireEvent.keyDown(link, { key: "Escape" });
  await eventually(() =>
    expect(document.activeElement).toBe(within(aside).getByRole("button", { name: "Setup steps" })),
  );
  expect(within(aside).queryAllByRole("listitem")).toHaveLength(0);
});

// A PERSON'S CHOICE WINS FOR THE PAGE VIEW, across the form closing and
// reopening. Mutation: let the form hold the choice alone.
test("a person's choice of the Setup steps outlasts the form that made it", () => {
  function Page() {
    const [shown, setShown] = useState(true);
    const [steps, setSteps] = useState<boolean | null>(null);
    return (
      <>
        <button type="button" onClick={() => setShown((x) => !x)}>
          Toggle form
        </button>
        {shown && stepsForm(false, { stepsOpen: steps, onStepsOpen: setSteps })}
      </>
    );
  }
  render(<Page />);
  fireEvent.click(screen.getByRole("button", { name: "Close Setup steps" }));
  fireEvent.click(screen.getByRole("button", { name: "Toggle form" }));
  fireEvent.click(screen.getByRole("button", { name: "Toggle form" }));
  const aside = screen.getByRole("complementary", { name: "Setup steps" });
  expect(within(aside).queryAllByRole("listitem")).toHaveLength(0);
  expect(within(aside).getByRole("button", { name: "Setup steps" })).toBeTruthy();
});

// REPLACING A KEY says the reason first and puts the steps away. Mutation: open the steps on a rotation.
test("a key replacement says its reason first and puts the steps away", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "GitLab",
          tool: stepsTool(true),
        },
      ]}
      title="GitLab"
      rotate="GitLab refused the secret key."
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByRole("heading", { name: "Replace the GitLab key" })).toBeTruthy();
  const reason = screen.getByText("GitLab refused the secret key.");
  const field = screen.getByLabelText("Access key");
  expect(reason.compareDocumentPosition(field) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  const aside = screen.getByRole("complementary", { name: "Setup steps" });
  expect(within(aside).queryAllByRole("listitem")).toHaveLength(0);
  expect(within(aside).getByRole("button", { name: "Setup steps" })).toBeTruthy();
});

/** Every `aria-controls` on the page that names no element, which axe refuses. */
function danglingControls(): string[] {
  return [...document.querySelectorAll("[aria-controls]")]
    .map((el) => el.getAttribute("aria-controls") ?? "")
    .filter((id) => id === "" || document.getElementById(id) === null);
}

// A TOGGLE NEVER POINTS AT NOTHING, open or put away, beside the form or in the
// narrow sheet. Mutation: unmount the box while it is put away, and the button
// names an id nothing carries.
test("the Setup steps' aria-controls always names an element that exists", async () => {
  const view = render(stepsForm(false));
  expect(danglingControls()).toEqual([]);
  fireEvent.click(screen.getByRole("button", { name: "Close Setup steps" }));
  expect(
    screen.getByRole("button", { name: "Setup steps" }).getAttribute("aria-controls"),
  ).toBeTruthy();
  expect(danglingControls()).toEqual([]);
  fireEvent.click(screen.getByRole("button", { name: "Setup steps" }));
  expect(danglingControls()).toEqual([]);
  view.unmount();

  const width = vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(480);
  try {
    render(stepsForm(false));
    expect(danglingControls()).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Setup steps" }));
    await screen.findByRole("dialog", { name: "Setup steps" });
    expect(danglingControls()).toEqual([]);
  } finally {
    width.mockRestore();
  }
});

// A FORM WITH NO STEPS STANDS ALONE: no column, no button. Mutation: draw the
// aside whatever the tool says and an empty landmark appears.
test("a form whose tool has no steps draws no Setup steps at all", () => {
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: checkable }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.queryByRole("complementary", { name: "Setup steps" })).toBeNull();
  expect(screen.queryByRole("button", { name: /Setup steps/ })).toBeNull();
});

// ON A NARROW PANE a title-row button opens the box in a sheet, only when
// pressed; Escape hands focus back. Mutation: open the sheet on mount.
test("on a narrow pane the Setup steps open from the title row in a sheet", async () => {
  const width = vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(480);
  try {
    render(stepsForm(false));
    expect(screen.queryByRole("complementary", { name: "Setup steps" })).toBeNull();
    const button = screen.getByRole("button", { name: "Setup steps" });
    expect(button.closest(".int-setup-head")).toBeTruthy();
    expect(button.getAttribute("aria-expanded")).toBe("false");
    button.focus();
    fireEvent.click(button);
    const sheet = await screen.findByRole("dialog", { name: "Setup steps" });
    expect(button.getAttribute("aria-expanded")).toBe("true");
    expect(stepTexts(sheet)).toEqual(STEP_TEXTS);
    fireEvent.keyDown(sheet, { key: "Escape" });
    await eventually(() =>
      expect(screen.queryByRole("dialog", { name: "Setup steps" })).toBeNull(),
    );
    await eventually(() => expect(document.activeElement).toBe(button));
  } finally {
    width.mockRestore();
  }
});

// THE NUMBERS HANG IN THE BOX'S ICON COLUMN, so the steps start where its title
// does. The title row exists only to hold the close button, and the sheet's own
// title names the steps once, so the sheet draws no box title and keeps its
// numbers in a gutter of their own. Mutation: draw the box in the sheet.
test("the Setup steps hang their numbers, and are named once beside the form and in the sheet", async () => {
  const view = render(stepsForm(false));
  const aside = screen.getByRole("complementary", { name: "Setup steps" });
  const list = within(aside).getByRole("list");
  expect(list.tagName).toBe("OL");
  expect(list.className).toContain("crewlet-list--hanging");
  expect(
    within(aside).getByRole("button", { name: "Close Setup steps" }).closest(".int-steps-title"),
  ).toBeTruthy();
  view.unmount();

  const width = vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(480);
  try {
    render(stepsForm(false));
    fireEvent.click(screen.getByRole("button", { name: "Setup steps" }));
    const sheet = await screen.findByRole("dialog", { name: "Setup steps" });
    expect(within(sheet).getByRole("list").className).not.toContain("crewlet-list--hanging");
    expect(sheet.querySelector(".int-steps-title")).toBeNull();
    expect(sheet.querySelector(".crewlet-callout__title")).toBeNull();
    expect(within(sheet).getAllByText("Setup steps")).toHaveLength(1);
  } finally {
    width.mockRestore();
  }
});

function renderCheckable() {
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: checkable }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "dd-key-1" } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));
}

/** The term and detail of every pair a result draws, in order. */
function pairs(): string[][] {
  return Array.from(document.querySelectorAll(".int-setup-tested dl > div")).map((pair) => [
    pair.querySelector("dt")?.textContent ?? "",
    pair.querySelector("dd")?.textContent ?? "",
  ]);
}

const keyWorks: SetupVerdict = {
  outcome: "works",
  summary: "Works. The key can manage the agents' applications.",
  facts: [
    { label: "Application", value: "crewlet-provisioner" },
    { label: "Projects", value: "3" },
    { label: "Expires", value: "2027-11-04" },
  ],
  warnings: [
    {
      title: "It can grant anything to any application.",
      action: "Give it a short expiry and rotate it.",
    },
    {
      title: "No rule limits it to a source address.",
      action: "On an engine with a fixed egress address, add a condition on `request.ip`.",
    },
  ],
};

// A RESULT SAYS ITS ANSWER, ITS FACTS AND EACH WARNING WITH ITS ACTION, all of
// it on the screen. Mutation: put any of them back behind a disclosure, or drop
// a kind from the render, and what is read below goes missing.
test("a result shows its status, its facts as pairs and every warning with its action", async () => {
  stubCheck(keyWorks);
  renderCheckable();
  const answer = await screen.findByText(keyWorks.summary);
  expect(answer.closest(".crewlet-status")?.textContent?.trim()).toBe(keyWorks.summary);
  expect(pairs()).toEqual([
    ["Application", "crewlet-provisioner"],
    ["Projects", "3"],
    ["Expires", "2027-11-04"],
  ]);
  expect(screen.queryByRole("button", { name: "Details" })).toBeNull();

  const callouts = Array.from(document.querySelectorAll(".int-verdict .crewlet-callout"));
  expect(callouts).toHaveLength(2);
  for (const [i, warning] of (keyWorks.warnings ?? []).entries()) {
    const callout = callouts[i] as HTMLElement;
    expect(callout.classList.contains("crewlet-callout--warning")).toBe(true);
    expect(callout.getAttribute("aria-live")).toBe("polite");
    expect(callout.querySelector(".crewlet-callout__title")?.textContent).toBe(warning.title);
    expect(callout.querySelector(".int-verdict-action")?.textContent).toBe(
      warning.action.replaceAll("`", ""),
    );
  }
  // WHAT THE ENGINE MARKED AS A VALUE IS DRAWN AS ONE, in the callout's own ink.
  expect(
    within(callouts[1] as HTMLElement)
      .getByText("request.ip")
      .closest("code"),
  ).toBeTruthy();
});

// A VALUE IS DRAWN AS IT CAME: a hyphenated address keeps its one face, and a
// vendor's own words cannot put a link in an administrator's console. Mutation:
// run values through the sentence marker and both assertions fail.
test("a fact's value is plain text, never marked up", async () => {
  stubCheck({
    outcome: "refused",
    summary: "Acme refused it.",
    facts: [
      { label: "Acts as", value: "provisioner@heron-identity.iam.gserviceaccount.com" },
      { label: "Acme said", value: "Sign in at [our portal](https://portal.example.com/x)" },
    ],
  });
  renderCheckable();
  await screen.findByText("Acme refused it.");
  const list = document.querySelector(".int-setup-tested dl") as HTMLElement;
  expect(list.querySelector("a, code")).toBeNull();
  expect(pairs()).toEqual([
    ["Acts as", "provisioner@heron-identity.iam.gserviceaccount.com"],
    ["Acme said", "Sign in at [our portal](https://portal.example.com/x)"],
  ]);
});

// A REFUSAL'S ACTIONS ARE IN THE DANGER TONE, and a failure whose summary is the
// problem draws its action with no title. Mutation: always warn in one tone, or
// require a title, and the lower half fails.
test("a refusal's action is drawn in the danger tone, with or without a title", async () => {
  stubCheck({
    outcome: "refused",
    summary: "The stack is out of date.",
    facts: [{ label: "Google said", value: "Access denied" }],
    warnings: [
      { action: "Run the CloudShell block again." },
      { title: "The trust anchor must hold this certificate.", action: "Run it again." },
    ],
  });
  renderCheckable();
  await screen.findByText("The stack is out of date.");
  expect(pairs()).toEqual([["Google said", "Access denied"]]);
  const callouts = Array.from(document.querySelectorAll(".int-verdict .crewlet-callout"));
  expect(callouts.map((c) => c.classList.contains("crewlet-callout--danger"))).toEqual([
    true,
    true,
  ]);
  expect(callouts[0]?.querySelector(".crewlet-callout__title")).toBeNull();
  expect(callouts[0]?.textContent).toContain("Run the CloudShell block again.");
  expect(callouts[1]?.querySelector(".crewlet-callout__title")?.textContent).toBe(
    "The trust anchor must hold this certificate.",
  );
});

// WHAT IS DONE AT THE APP IS A BUTTON THAT GOES THERE, as on a finding, and stands in the
// callout of its own warning. Mutation: leave the address out of the callout.
test("a warning that says where it is done has a button to there", async () => {
  stubCheck({
    outcome: "partly",
    summary: "Not everything works.",
    warnings: [
      {
        title: "Pager does not let the key read its log.",
        action: "Add Log: Read.",
        action_url: "https://pager.example.com/keys",
      },
      { title: "Some alerts are hidden.", action: "Look at Pager." },
    ],
  });
  renderCheckable();
  await screen.findByText("Not everything works.");
  const [there, nowhere] = Array.from(
    document.querySelectorAll<HTMLElement>(".int-verdict .crewlet-callout"),
  );
  const link = within(there!).getByRole("link", { name: /^Fix on Pager/ });
  expect(link.getAttribute("href")).toBe("https://pager.example.com/keys");
  expect(link.getAttribute("target")).toBe("_blank");
  expect(within(nowhere!).queryByRole("link")).toBeNull();
});

// AN ANSWER WITH NOTHING BEHIND IT DRAWS NOTHING BEHIND IT: an outage that said
// only its status, and an unchecked field, leave no empty block under the
// control. Mutation: always render the block and the query finds it.
test("a result with no facts or warnings draws only its status", async () => {
  stubCheck({ outcome: "unchecked", summary: "It is proved when it is pasted." });
  renderCheckable();
  await screen.findByText("It is proved when it is pasted.");
  expect(document.querySelector(".int-verdict")).toBeNull();
});

// THE TEST STANDS WITH THE FORM'S BUTTONS and its result right above them, also where the
// field it is told of is folded away. Mutation: draw the control under its field, and it is
// inside the closed fold.
test("the test of a folded field stands with the form's buttons, its result above them", async () => {
  stubCheck(keyWorks);
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...checkable,
            requirements: checkable.requirements.map((r) => ({
              ...r,
              connect: r.field === "site",
              required: r.field === "site",
            })),
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const button = screen.getByRole("button", { name: "Test key" });
  const box = screen.getByLabelText(/^API key/);
  expect(box.closest("details")?.open).toBe(false);
  expect(button.closest("details")).toBeNull();
  const actions = button.closest(".int-setup-actions") as HTMLElement;
  expect(within(actions).getByRole("button", { name: "Cancel" })).toBeTruthy();

  fireEvent.change(box, { target: { value: "dd-key-1" } });
  fireEvent.click(button);
  const said = await screen.findByText(keyWorks.summary);
  expect(said.closest(".int-setup-tested")?.nextElementSibling).toBe(actions);
});

// WHAT WORKS IN PART IS NOT GREEN: a key that is taken beside one that is refused read as
// "Works" in the tone of one that does. Mutation: give it the tone of what works.
test("a test that finds one key refused is a warning, not a success", async () => {
  stubCheck({
    outcome: "partly",
    summary: "Not everything works.",
    warnings: [{ title: "Pager refused the read key.", action: "Create a new one." }],
  });
  renderCheckable();
  const status = (await screen.findByText("Not everything works.")).closest(".crewlet-status");
  expect(status?.querySelector(".crewlet-status-dot--warning")).toBeTruthy();
  expect(status?.querySelector(".crewlet-status-dot--success")).toBeNull();
  expect(screen.getByText("Pager refused the read key.")).toBeTruthy();
});

/** The engine's answer while a module's program is not ready on the node that answers. */
const notReady = () =>
  engineJson({ error: "module_not_ready", reason: "it is still getting ready" }, 503, {
    "Retry-After": "1",
  });

const waitsForPager = "Pager is still getting ready on this server";

// A TEST THAT CAME BEFORE THE INTEGRATION WAS READY GOES ON BY ITSELF, once it is.
// Mutation: say the refusal, as any other.
test("a test waits for an integration that is getting ready", async () => {
  vi.useFakeTimers();
  let asked = 0;
  stubFetch((path) => {
    if (!path.endsWith("/verify")) return new Response("[]", { status: 200 });
    return ++asked < 3 ? notReady() : new Response(JSON.stringify(keyWorks), { status: 200 });
  });
  renderCheckable();
  await act(() => vi.advanceTimersByTimeAsync(999));
  expect(screen.getByText(waitsForPager)).toBeTruthy();
  expect(asked).toBe(1);
  expect((screen.getByRole("button", { name: "Testing" }) as HTMLButtonElement).disabled).toBe(
    true,
  );
  await act(() => vi.advanceTimersByTimeAsync(1_001));
  expect(asked).toBe(3);
  expect(screen.getByText(keyWorks.summary)).toBeTruthy();
  expect(screen.queryByText(waitsForPager)).toBeNull();
});

// NOBODY WAITS FOR THE ANSWER ABOUT A VALUE THAT IS GONE. Mutation: ask on, and it comes to
// stand beside another one.
test("typing over the key lets go of a test that waits", async () => {
  vi.useFakeTimers();
  let asked = 0;
  stubFetch((path) => {
    if (path.endsWith("/verify")) asked++;
    return path.endsWith("/verify") ? notReady() : new Response("[]", { status: 200 });
  });
  renderCheckable();
  await act(() => vi.advanceTimersByTimeAsync(500));
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "dd-key-2" } });
  await act(() => vi.advanceTimersByTimeAsync(10_000));
  expect(asked).toBe(1);
  expect(screen.queryByText(waitsForPager)).toBeNull();
  expect(screen.getByRole("button", { name: "Test key" })).toBeTruthy();
});

// A SAVE WAITS AS A TEST DOES, since what is saved is judged first. Mutation: say that
// nothing was saved, for the person to try again.
test("a save waits for an integration that is getting ready", async () => {
  vi.useFakeTimers();
  let asked = 0;
  stubFetch((path) => {
    if (!path.endsWith("/inputs")) return new Response("[]", { status: 200 });
    return ++asked < 2 ? notReady() : new Response(JSON.stringify({}), { status: 200 });
  });
  const onDone = vi.fn();
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: checkable }]}
      title="Pager"
      onClose={() => {}}
      onDone={onDone}
    />,
  );
  fireEvent.change(screen.getByLabelText("Pager site"), {
    target: { value: "us.pager.example.com" },
  });
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "dd-key-1" } });
  fireEvent.click(screen.getByRole("button", { name: /^(Connect|Save)$/ }));
  await act(() => vi.advanceTimersByTimeAsync(999));
  expect(screen.getByText(waitsForPager)).toBeTruthy();
  expect(onDone).not.toHaveBeenCalled();
  await act(() => vi.advanceTimersByTimeAsync(1));
  expect(onDone).toHaveBeenCalled();
  expect(screen.queryByText(waitsForPager)).toBeNull();
});

// WHAT WAS SAID WORD FOR WORD IS FOLDED, since the answer says what it comes to. Mutation:
// draw it as one more fact.
test("a failure's own words wait behind a disclosure", async () => {
  const said = 'Get "https://pager.example.com/v1/me": dial tcp: connection refused';
  stubCheck({ outcome: "unreachable", summary: "Pager could not be reached.", said });
  renderCheckable();
  await screen.findByText("Pager could not be reached.");
  const words = screen.getByText(said);
  expect(words.closest("[hidden]")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Details" }));
  expect(words.closest("[hidden]")).toBeNull();
});

// A TOOL OF SEVERAL SURFACES HAS ONE TEST, which checks each that has what it needs and says
// whose answer is whose. Mutation: draw one control for each.
test("one test checks every surface of a tool that has what it needs", async () => {
  const { checks } = stubCheck({ outcome: "works", summary: "Works." });
  const surface = (key: string, name: string) => ({
    name,
    tool: {
      ...checkable,
      key,
      requirements: checkable.requirements.map((r) => ({ ...r, label: `${name} ${r.label}` })),
    },
  });
  render(
    <SetupForm
      sections={[surface("pager", "Pager"), surface("rota", "Rota"), surface("wall", "Wall")]}
      title="Acme"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  for (const name of ["Pager", "Rota"]) {
    fireEvent.change(screen.getByLabelText(`${name} API key`), { target: { value: "k" } });
  }
  fireEvent.click(screen.getByRole("button", { name: "Test" }));
  expect(await screen.findAllByText("Works.")).toHaveLength(2);
  expect(checks.map((c) => c.path)).toEqual([
    "/setup/integrations/pager/verify",
    "/setup/integrations/rota/verify",
  ]);
  expect(screen.getAllByRole("heading", { level: 4 }).map((h) => h.textContent)).toEqual([
    "Pager",
    "Rota",
  ]);
});

/**
 * Two keys the app checks together, the way the engine declares Pager's:
 * the application key carries the one check, made with the region and the
 * API key, and the API key has no test of its own.
 */
const together: SetupToolState = {
  ...tool,
  requirements: [
    req({
      field: "site",
      label: "Pager region",
      kind: "choice",
      default: "eu.pager.example.com",
      choices: [
        { value: "eu.pager.example.com", label: "eu.pager.example.com" },
        { value: "us.pager.example.com", label: "us.pager.example.com" },
      ],
      config_path: "integrations.pager.provisioning.site",
    }),
    req({
      field: "api_key",
      label: "API key",
      kind: "secret",
      connect: true,
      check_note: "It is tested together with the application key.",
      config_path: "integrations.pager.provisioning.api_key",
    }),
    req({
      field: "app_key",
      label: "Application key",
      kind: "secret",
      checkable: true,
      check_with: ["site", "api_key"],
      connect: true,
      config_path: "integrations.pager.provisioning.app_key",
    }),
  ],
};

function renderTogether() {
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: together }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
}

/** The sentence a disabled control is described by, or "" when it has none. */
function reasonOf(button: HTMLElement): string {
  return (button.getAttribute("aria-describedby") ?? "")
    .split(/\s+/)
    .map((id) => document.getElementById(id)?.textContent ?? "")
    .join(" ")
    .trim();
}

// ONE TEST FOR KEYS CHECKED TOGETHER, after all of them. Mutation: draw a control per checkable field and ignore
// check_with, and the control is named "Test key" and this goes red.
test("keys checked together share one test, placed after them", () => {
  stubCheck({ outcome: "works", summary: "unused" });
  renderTogether();
  const buttons = screen.getAllByRole("button", { name: /^Test key/ });
  expect(buttons.map((b) => b.textContent)).toEqual(["Test keys"]);
  const appKey = screen.getByLabelText("Application key");
  expect(
    appKey.compareDocumentPosition(buttons[0]!) & Node.DOCUMENT_POSITION_FOLLOWING,
  ).toBeTruthy();
});

// ENABLED ONLY WHEN THE CHECK CAN BE MADE, and saying why not until then.
// Mutation: gate the control on the application key's box alone and it is
// enabled with only that key typed.
test("the shared test waits for both keys and says which are missing", () => {
  stubCheck({ outcome: "works", summary: "unused" });
  renderTogether();
  const button = () => screen.getByRole("button", { name: "Test keys" });

  expect(button().getAttribute("aria-disabled")).toBe("true");
  expect(reasonOf(button())).toBe("Fill in API key and Application key to test the keys together");

  fireEvent.change(screen.getByLabelText("Application key"), { target: { value: "fake-app" } });
  expect(button().getAttribute("aria-disabled")).toBe("true");
  expect(reasonOf(button())).toBe("Fill in API key to test the keys together");

  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "fake-api" } });
  expect(button().getAttribute("aria-disabled")).not.toBe("true");
  expect(reasonOf(button())).toBe("");
});

// A QUESTION THAT MAY BE LEFT OUT HOLDS NO TEST BACK, not even its own, and a box somebody
// emptied is tested as empty. Mutations: wait for every box; leave an emptied one out of the
// request, and the engine tests what is stored for it.
test("a test of optional answers can be made with none of them given", async () => {
  const { checks } = stubCheck({ outcome: "unchecked", summary: "Nothing to test yet." });
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({ field: "team", label: "Team", required: false, value: "acme", present: true }),
              req({
                field: "projects",
                label: "Projects",
                required: false,
                checkable: true,
                connect: true,
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const button = screen.getByRole("button", { name: "Test connection" });
  expect(button.getAttribute("aria-disabled")).not.toBe("true");
  fireEvent.change(screen.getByLabelText(/^Team/), { target: { value: "" } });
  fireEvent.click(button);
  await screen.findByText("Nothing to test yet.");
  expect(checks.map((c) => c.body)).toEqual([
    { field: "projects", value: "", values: { team: "" } },
  ]);
});

// ONE CLICK, ONE CHECK OF BOTH KEYS, ONE RESULT. Mutation: send only the
// application key and the body loses the API key.
test("the shared test checks both keys in one request and shows one result", async () => {
  const { checks } = stubCheck({
    outcome: "works",
    summary: "Works. Both keys are valid.",
    facts: [
      { label: "Organization", value: "Acme" },
      { label: "They can read", value: "Users, roles and webhooks" },
    ],
  });
  renderTogether();
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "fake-api" } });
  fireEvent.change(screen.getByLabelText("Application key"), { target: { value: "fake-app" } });
  fireEvent.click(screen.getByRole("button", { name: "Test keys" }));

  await screen.findByText(/^Works\. Both keys are valid/);
  expect(checks).toEqual([
    {
      path: "/setup/integrations/pager/verify",
      body: {
        field: "app_key",
        value: "fake-app",
        values: { site: "eu.pager.example.com", api_key: "fake-api" },
      },
    },
  ]);
  expect(document.querySelectorAll(".int-setup-tested .crewlet-status")).toHaveLength(1);
});

// A FAILURE NAMES THE KEY THAT FAILED, in the engine's words and the danger
// tone. Mutation: drop the shared control and there is nothing to press.
test("a failed shared test names the failing key", async () => {
  const detail = "The API key is valid, but Pager refused the application key.";
  stubCheck({
    outcome: "refused",
    summary: detail,
    facts: [{ label: "Pager said", value: "Forbidden" }],
  });
  renderTogether();
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "fake-api" } });
  fireEvent.change(screen.getByLabelText("Application key"), { target: { value: "fake-bad" } });
  fireEvent.click(screen.getByRole("button", { name: "Test keys" }));

  const verdict = await screen.findByText(detail);
  expect(
    verdict.closest(".crewlet-status")?.querySelector(".crewlet-status-dot--danger"),
  ).toBeTruthy();
});

// A RESULT ABOUT BOTH KEYS IS STALE WHEN EITHER CHANGES, the API key's box
// included, though the check is told of the application key. Mutation:
// clear only the edited field's own result and the API key edit leaves it.
test("editing either key clears the shared result", async () => {
  const detail = "Pager refused the API key.";
  stubCheck({ outcome: "refused", summary: detail });
  renderTogether();
  const api = screen.getByLabelText("API key");
  const app = screen.getByLabelText("Application key");
  fireEvent.change(api, { target: { value: "fake-api" } });
  fireEvent.change(app, { target: { value: "fake-app" } });

  fireEvent.click(screen.getByRole("button", { name: "Test keys" }));
  await screen.findByText(detail);
  fireEvent.change(api, { target: { value: "fake-api-2" } });
  expect(screen.queryByText(detail)).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: "Test keys" }));
  await screen.findByText(detail);
  fireEvent.change(app, { target: { value: "fake-app-2" } });
  expect(screen.queryByText(detail)).toBeNull();
});

// A CHECK IS SENT ALL THAT IS TYPED, so its result goes with any of it, a field it can do
// without too. Mutation: clear only the results of a check that waits for the field.
test("editing an optional field clears the result of the check it was sent with", async () => {
  stubCheck({
    outcome: "partly",
    summary: "Not everything works.",
    warnings: [{ action: "Look." }],
  });
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...checkable,
            requirements: [
              ...checkable.requirements,
              req({
                field: "read_key",
                label: "Read key",
                kind: "secret",
                required: false,
                connect: true,
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const optional = screen.getByLabelText(/^Read key/);
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "k" } });
  fireEvent.change(optional, { target: { value: "dead" } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));
  await screen.findByText("Not everything works.");
  fireEvent.change(optional, { target: { value: "good" } });
  expect(screen.queryByText("Not everything works.")).toBeNull();
});

// A HELD KEY STAYS WHEN ITS BOX IS LEFT EMPTY, said under the box
// until something is typed. Mutation: drop the caption's condition on the
// box being empty and it stays beside a typed key.
test("an empty box over a held key says the stored key stays", () => {
  stubCheck({ outcome: "works", summary: "unused" });
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...together,
            requirements: together.requirements.map((r) =>
              r.field === "app_key" ? { ...r, present: true } : r,
            ),
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const caption = "A key is stored. Leave this empty to keep it.";
  expect(screen.getByText(caption)).toBeTruthy();
  fireEvent.change(screen.getByLabelText("Application key"), { target: { value: "fake-app" } });
  expect(screen.queryByText(caption)).toBeNull();
});

// AN EMPTY REQUIRED ANSWER IS CAUGHT BEFORE THE WRITE, on its field: the
// engine refuses the same thing, but only after the request, in config paths.
// Mutation: check only gated fields in submit and the POST goes out.
test("an empty required field is marked on the form and nothing is sent", async () => {
  const spy = stubFetch(
    () => new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 }),
  );
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [
              ...tool.requirements,
              req({
                field: "site",
                label: "Site",
                connect: true,
                config_path: "integrations.pager.site",
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  const field = screen.getByLabelText(/^Site/);
  await eventually(() => expect(field.getAttribute("aria-invalid")).toBe("true"));
  expect(sent(spy)).toBeUndefined();
  const banner = document.querySelector(".crewlet-callout--danger");
  expect(banner?.textContent).toMatch(/not filled in yet/);
  expect(field.closest(".crewlet-form-field")?.textContent).toMatch(/Fill this in/);
});

// A REFUSAL LINE THAT NAMES A FIELD ON THE FORM IS SAID UNDER THAT FIELD, and
// only the rest stays in the banner. Mutation: send every config refusal to
// the banner and the token's line is not on the field.
test("a config refusal's lines go under the fields their paths name", async () => {
  stubFetch(() =>
    engineJson(
      {
        error: "config_invalid",
        detail:
          "integrations.pager.site required value missing: the region your account is in\n" +
          "knowledge.backend conflicting settings: something else",
      },
      400,
    ),
  );
  render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [
              ...tool.requirements,
              req({
                field: "site",
                label: "Site",
                connect: true,
                required: false,
                config_path: "integrations.pager.site",
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  const field = screen.getByLabelText(/^Site/);
  await eventually(() => expect(field.getAttribute("aria-invalid")).toBe("true"));
  const banner = document.querySelector(".crewlet-callout--danger");
  expect(banner?.textContent).toMatch(/knowledge.backend/);
  expect(banner?.textContent).not.toMatch(/integrations.pager.site/);
  expect(field.closest(".crewlet-form-field")?.textContent).toMatch(/region your account is in/);
});

// THE FORM WAITS FOR THE PAGE TO READ ITS WRITE: closing at once redrew the
// page from a reading older than the write, its "not connected" view under a
// "connected" toast. Mutation: call onClose before awaiting onDone and it
// closes while the reading is still on its way.
test("a landed write keeps the form busy until the page has read it", async () => {
  stubFetch(
    () => new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 }),
  );
  let settle: () => void = () => {};
  const onClose = vi.fn();
  render(
    <ToastProvider>
      <SetupForm
        sections={[{ name: "Pager", tool }]}
        title="Pager"
        onClose={onClose}
        onDone={() => new Promise<void>((resolve) => (settle = resolve))}
      />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Connect" }));
  expect(await screen.findByRole("button", { name: "Connecting" })).toBeTruthy();
  await settled(() => onClose.mock.calls.length);
  expect(onClose).not.toHaveBeenCalled();
  settle();
  await eventually(() => expect(onClose).toHaveBeenCalled());
});

// AN UNTOUCHED CONNECT FORM IS CHECKED TOO: it writes nothing yet, so the
// check over "what is about to be written" skipped it and the reader met
// "Nothing to submit". Mutation: check only the surfaces with a payload and
// the fields are unmarked under that sentence.
test("an empty connect form marks its required fields before anything is sent", async () => {
  const spy = stubFetch(
    () => new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 }),
  );
  const org: SetupToolState = {
    ...tool,
    key: "pager",
    requirements: [
      req({
        field: "org_id",
        label: "Organization ID",
        kind: "id",
        connect: true,
        config_path: "integrations.pager.org_id",
      }),
      req({
        field: "api_key",
        label: "Organization key",
        kind: "secret",
        connect: true,
        config_path: "integrations.pager.api_key",
      }),
    ],
  };
  render(
    <SetupForm
      sections={[{ name: "Pager", tool: org }]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Connect" }));
  await eventually(() =>
    expect(screen.getByLabelText(/Organization ID/).getAttribute("aria-invalid")).toBe("true"),
  );
  expect(screen.getByLabelText(/Organization key/).getAttribute("aria-invalid")).toBe("true");
  expect(screen.queryByText(/Nothing to submit/)).toBeNull();
  expect(sent(spy)).toBeUndefined();
});

// A REQUIRED FIELD IS NEVER FOLDED AND NEVER CALLED OPTIONAL, whatever app
// declares it. A field the app cannot work without, declared without
// `connect`, sat closed under "More settings" while the engine refused the
// save for it by a config path. Mutation: fold by `connect` alone, and the
// fallback seat is inside the fold again.
test("a required field stands up front, wherever the app declared it", () => {
  const { baseElement } = render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [
              req({ field: "api_key", label: "API key", kind: "secret", connect: true }),
              req({ field: "route_to", label: "Fallback seat", kind: "handle", choices: [] }),
              req({ field: "handle_tag", label: "Owner tag key", required: false }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const more = baseElement.querySelector("details.int-form-more") as HTMLDetailsElement;
  const seat = screen.getByText("Fallback seat").closest(".field") as HTMLElement;
  expect(more.contains(seat)).toBe(false);
  expect(seat.textContent).not.toMatch(/optional/i);
  expect(more.contains(screen.getByText("Owner tag key").closest(".field"))).toBe(true);
  expect(more.querySelector("summary")?.textContent).toBe("More settings (1)");
});

// AN ERROR IS ABOUT THE VALUE IT JUDGED: answering a marked field takes its
// error off, and the banner counts what is still unanswered. Mutation: keep
// field errors until the next submit, and a filled Site still reads "Fill this
// in to continue." under "2 answers".
test("answering a marked field clears its error and the banner counts what is left", async () => {
  stubFetch(() => new Response("{}", { status: 200 }));
  const { baseElement } = render(
    <SetupForm
      sections={[
        {
          name: "Pager",
          tool: {
            ...tool,
            requirements: [
              req({
                field: "site",
                label: "Site",
                connect: true,
                config_path: "integrations.pager.site",
              }),
              req({
                field: "region",
                label: "Region",
                connect: true,
                config_path: "integrations.pager.region",
              }),
            ],
          },
        },
      ]}
      title="Pager"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  await eventually(() =>
    expect(screen.getByText("2 answers are not filled in yet.")).toBeDefined(),
  );
  const site = screen.getByLabelText(/^Site/);
  expect(site.closest(".field")?.textContent).toContain("Fill this in to continue.");
  fireEvent.change(site, { target: { value: "us.pager.example.com" } });
  expect(site.closest(".field")?.textContent).not.toContain("Fill this in to continue.");
  expect(screen.getByText("One answer is not filled in yet.")).toBeDefined();
  fireEvent.change(screen.getByLabelText(/^Region/), { target: { value: "eu1" } });
  expect(baseElement.textContent).not.toContain("not filled in yet");
});

/** Acme Cloud before anything is saved: a key Crewlet makes first, and a live block. */
const cloud: SetupToolState = {
  key: "cloud",
  configured: false,
  enabled: false,
  satisfied: false,
  agents_waiting: [],
  inbound_path: "",
  requirements: [
    req({
      field: "identity_project",
      label: "Identity project ID",
      kind: "id",
      config_path: "integrations.cloud.settings.identity_project",
      default: "crewlet-nimbus-cda2",
      connect: true,
    }),
    req({
      field: "federation_key",
      label: "Federation key",
      kind: "secret",
      mintable: true,
      mint_first: true,
      config_path: "integrations.cloud.settings.federation_key",
      connect: true,
    }),
  ],
};

// A KEY THE FORM COULD NOT MAKE says why in the engine's words, and who
// answered where the engine did not ([RestError.unanswered]). Mutation: word
// it from the body alone, as the form did, and the gateway's detail reads as
// the engine's.
test.each([
  [
    "a gateway's",
    () =>
      new Response(JSON.stringify({ error: "bad_gateway", detail: "upstream connect error" }), {
        status: 502,
      }),
    "Something in front of the engine answered 502. Close the form and open it again to retry.",
  ],
  [
    "the engine's",
    () => engineJson({ error: "unavailable", detail: "the store is busy" }, 503),
    "The store is busy. Close the form and open it again to retry.",
  ],
])("a key %s answer refused to make says who refused it", async (_whose, mint, said) => {
  stubFetch((path) =>
    path.endsWith("/inputs")
      ? mint()
      : new Response(JSON.stringify({ secrets: [] }), { status: 200 }),
  );
  render(
    <SetupForm
      sections={[{ name: "Acme Cloud", tool: cloud }]}
      title="Acme Cloud"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const callout = (await screen.findByText("Crewlet could not make the setup block's key")).closest(
    ".crewlet-callout",
  );
  expect(callout?.textContent).toContain(said);
});

test("Acme Cloud's key is made as the form opens, and its block follows the typed project", async () => {
  const held: SetupToolState = {
    ...cloud,
    requirements: cloud.requirements.map((r) =>
      r.field === "federation_key"
        ? {
            ...r,
            present: true,
            public: {
              text: "IDENTITY=crewlet-nimbus-cda2",
              language: "sh",
              live: true,
              drawn_from: ["identity_project"],
            },
          }
        : r,
    ),
  };
  const spy = stubFetch((path, init) => {
    if (path.endsWith("/inputs")) return new Response("{}", { status: 201 });
    if (path.endsWith("/draw")) {
      const { values } = JSON.parse(String(init?.body)) as { values: Record<string, string> };
      if (values.identity_project === "Nimbus-IDs")
        return engineJson(
          {
            error: "invalid_input",
            detail: "This is not an Acme Cloud project ID.",
            field: "identity_project",
          },
          400,
        );
      return new Response(
        JSON.stringify({
          public: { text: `IDENTITY=${values.identity_project}`, language: "sh", live: true },
        }),
        { status: 200 },
      );
    }
    return new Response(JSON.stringify({ secrets: [] }), { status: 200 });
  });
  function Page() {
    const [tool, setTool] = useState(cloud);
    return (
      <SetupForm
        sections={[{ name: "Acme Cloud", tool }]}
        title="Acme Cloud"
        onClose={() => {}}
        onDone={() => setTool(held)}
      />
    );
  }
  render(<Page />);
  await eventually(() => expect(screen.getByText("IDENTITY=crewlet-nimbus-cda2")).toBeTruthy());
  const mints = spy.mock.calls.filter(([input]) => String(input).endsWith("/inputs"));
  expect(mints).toHaveLength(1);
  expect(JSON.parse(String(mints[0]?.[1]?.body))).toMatchObject({ generate: ["federation_key"] });
  fireEvent.change(screen.getByLabelText("Identity project ID"), {
    target: { value: "nimbus-ids" },
  });
  await eventually(() => expect(screen.getByText("IDENTITY=nimbus-ids")).toBeTruthy());
  fireEvent.change(screen.getByLabelText("Identity project ID"), {
    target: { value: "Nimbus-IDs" },
  });
  await eventually(() =>
    expect(screen.getByText("This is not an Acme Cloud project ID.")).toBeTruthy(),
  );
  expect(screen.queryByText(/IDENTITY=/)).toBeNull();
});
