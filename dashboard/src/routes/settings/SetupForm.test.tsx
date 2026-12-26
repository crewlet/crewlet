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
import { cleanup, fireEvent, render as rtlRender, screen, within } from "@testing-library/react";

// uilet's PROVIDER, which is the one `app/App.tsx` mounts now. Our own
// context is no longer supplied anywhere, so a form tested under it would
// pass while writing its confirmation into a hook nothing is listening to.
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import { afterEach, expect, test, vi } from "vitest";
import {
  HELD,
  SetupForm,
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
    config_path: "integrations.datadog.f",
    required: true,
    present: false,
    resolved: false,
    ...over,
  };
}

const tool: SetupToolState = {
  key: "datadog",
  configured: false,
  enabled: false,
  satisfied: false,
  form_complete: false,
  agents_waiting: [],
  inbound_path: "/webhooks/datadog",
  public_url: "https://engine.example.com/webhooks/datadog",
  requirements: [
    req({
      field: "enabled",
      label: "Accept Datadog deliveries",
      kind: "toggle",
      config_path: "integrations.datadog.enabled",
    }),
    req({
      field: "webhook_token",
      label: "Shared token",
      kind: "secret",
      mintable: true,
      secret_name: "DATADOG_WEBHOOK_TOKEN",
      config_path: "integrations.datadog.webhook_token",
      blocks: "credential_missing",
    }),
    req({
      field: "route_to",
      label: "Fallback seat",
      kind: "handle",
      config_path: "integrations.datadog.route_to",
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
      config_path: "integrations.datadog.handle_tag",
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
      sections={[{ name: "Datadog", tool }]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByText("Fallback seat")).toBeDefined();
  expect(screen.getByText("Owner tag key")).toBeDefined();
  expect(screen.getByText(/Accept Datadog deliveries/)).toBeDefined();
});

// A MINTABLE SECRET HAS NO INPUT. Asking a person to invent a shared token is
// asking them to invent a password.
test("a mintable secret is not on the form at all", () => {
  const { baseElement } = render(
    <SetupForm
      sections={[{ name: "Datadog", tool }]}
      title="Datadog"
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
          name: "GitLab",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({
                field: "admin_token",
                label: "Group Owner token",
                kind: "secret",
                secret_name: "GITLAB_ADMIN_TOKEN",
                required: true,
                present: true,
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
  expect(screen.queryByText(/GITLAB_ADMIN_TOKEN/)).toBeNull();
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
          name: "GitLab",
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
      title="GitLab"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText("Instance"), { target: { value: "https://gitlab.com" } });
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  await eventually(() => expect(spy).toHaveBeenCalled());

  const body = JSON.parse(String(sent(spy)?.body)) as {
    values: Record<string, string>;
  };
  expect(body.values.url).toBe("https://gitlab.com");
  expect("admin_token" in body.values).toBe(false);
});

// A SHARED VALUE IS ASKED ONCE AND WRITTEN TO EVERY SURFACE.
//
// Atlassian is two config blocks and one product family: the account email
// and the API token are the same Atlassian account, and asking for each of
// them twice under two headings in one form is one question with two
// inputs, which eventually holds two answers.
test("a shared field appears once and is submitted to both surfaces", async () => {
  const spy = stubFetch(
    () => new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 }),
  );
  const atlassian = (key: string, own: string) => ({
    ...tool,
    key,
    configured: true,
    requirements: [
      // Optional here, so the empty site addresses do not stop the write this is about.
      req({ field: "url", label: own, kind: "url", connect: true, required: false }),
      req({ field: "email", label: "Account email", kind: "text", connect: true, shared: true }),
    ],
  });
  render(
    <SetupForm
      sections={[
        { name: "Jira", tool: atlassian("jira", "Jira site") },
        { name: "Confluence", tool: atlassian("confluence", "Confluence site") },
      ]}
      title="Atlassian"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );

  // ONCE on screen, though both surfaces declare it.
  expect(screen.getAllByText("Account email").length).toBe(1);
  // And each surface still asks for its own address, which is not shared.
  expect(screen.getByText("Jira site")).toBeTruthy();
  expect(screen.getByText("Confluence site")).toBeTruthy();

  fireEvent.change(screen.getByLabelText(/Account email/), {
    target: { value: "ops@example.com" },
  });
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));

  // WRITTEN TO BOTH. Submitting only what was on screen would leave the
  // second block without the value the first one collected.
  //
  // COUNTED AS WRITES rather than as requests: the form also READS the
  // company's sealed entry names when it opens, so waiting for two requests
  // stopped waiting before the second block was written. See [sent].
  const writes = () =>
    spy.mock.calls.filter(([, init]) => String(init?.method ?? "GET").toUpperCase() !== "GET");
  await eventually(() => expect(writes().length).toBe(2));
  for (const [, init] of writes()) {
    const body = JSON.parse(String(init?.body)) as { values: Record<string, string> };
    expect(body.values.email).toBe("ops@example.com");
  }
});

// TWO SURFACES, ONE FIELD NAME, TWO DIFFERENT VALUES.
//
// Jira and Confluence both declare `url` and they are different addresses.
// Keyed on the name alone the second section's value overwrote the first's,
// so the Jira site input showed the Confluence address, and saving would
// have written it into Jira's block.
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
        { name: "Jira", tool: surface("jira", "Jira site", "https://acme.atlassian.net") },
        {
          name: "Confluence",
          tool: surface("confluence", "Confluence site", "https://acme.atlassian.net/wiki"),
        },
      ]}
      title="Atlassian"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  // Without the scheme, which a url field wears as an affix rather than
  // holding in the box. What this asserts is that the two boxes hold
  // DIFFERENT values, which is what one field name across two surfaces got
  // wrong.
  expect((screen.getByLabelText("Jira site") as HTMLInputElement).value).toBe("acme.atlassian.net");
  expect((screen.getByLabelText("Confluence site") as HTMLInputElement).value).toBe(
    "acme.atlassian.net/wiki",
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
          name: "Datadog",
          tool: {
            ...tool,
            requirements: [
              req({
                field: "site",
                label: "Datadog region",
                kind: "text",
                connect: true,
                required: false,
              }),
              req({
                field: "enabled",
                label: "Accept Datadog deliveries",
                kind: "toggle",
                hidden: true,
                default: "true",
              }),
            ],
          },
        },
      ]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.queryByText("Accept Datadog deliveries")).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  await eventually(() => expect(spy).toHaveBeenCalled());
  const body = JSON.parse(String(sent(spy)?.body)) as {
    values: Record<string, string>;
  };
  expect(body.values.enabled).toBe("true");
});

// A LINK THAT NEEDS AN ANSWER IS NOT A LINK UNTIL IT HAS ONE.
//
// Atlassian's API keys live at a per-organization address, so until somebody
// has typed the organization id there is no page to open, and a link to the
// console's front door sends them somewhere they then have to navigate out
// of, which is worse than no link at all.
test("a templated vendor link waits for the field it needs", () => {
  const url = "https://admin.atlassian.com/o/{org_id}/api-keys";
  const at = (org_id = "") => vendorLink(url, (field) => ({ org_id })[field] ?? "");
  expect(at()).toBe("");
  expect(at("   ")).toBe("");
  expect(at("f124-abc")).toBe("https://admin.atlassian.com/o/f124-abc/api-keys");
  // AND AN ANSWER IS ESCAPED, because it lands in a path.
  expect(at("a/b")).toBe("https://admin.atlassian.com/o/a%2Fb/api-keys");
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
      sections={[{ name: "Datadog", tool }]}
      title="Datadog"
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
        path: "integrations.datadog.webhook_token",
      },
      409,
    ),
  );
  render(
    <SetupForm
      sections={[{ name: "Datadog", tool }]}
      title="Datadog"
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
  expect(screen.getByText(/integrations.datadog.webhook_token/)).toBeDefined();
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
          name: "Cloudflare",
          tool: {
            ...tool,
            key: "cloudflare",
            requirements: [
              req({
                field: "api_token",
                label: "Provisioner token",
                kind: "secret",
                connect: true,
                secret_name: "CLOUDFLARE_API_TOKEN",
                config_path: "integrations.cloudflare.provisioning.api_token",
              }),
            ],
          },
        },
      ]}
      title="Cloudflare"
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
        path: "integrations.cloudflare.provisioning.api_token",
      },
      400,
    ),
  );
  render(
    <SetupForm
      sections={[
        {
          name: "Cloudflare",
          tool: {
            ...tool,
            key: "cloudflare",
            requirements: [
              req({
                field: "api_token",
                label: "Provisioner token",
                kind: "secret",
                connect: true,
                secret_name: "CLOUDFLARE_API_TOKEN",
                config_path: "integrations.cloudflare.provisioning.api_token",
              }),
            ],
          },
        },
      ]}
      title="Cloudflare"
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
          path: "integrations.cloudflare.provisioning.api_token",
        }),
        { status: 400 },
      ),
  );
  render(
    <SetupForm
      sections={[
        {
          name: "Cloudflare",
          tool: {
            ...tool,
            key: "cloudflare",
            requirements: [
              req({
                field: "api_token",
                label: "Provisioner token",
                kind: "secret",
                connect: true,
                secret_name: "CLOUDFLARE_API_TOKEN",
                config_path: "integrations.cloudflare.provisioning.api_token",
              }),
            ],
          },
        },
      ]}
      title="Cloudflare"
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

// THE FORM SAYS WHAT CONNECTING DOES BEFORE IT ASKS FOR ANYTHING.
//
// A form that opens with a credential field asks for a secret before saying
// what it is for. The sentence comes from the engine, with the app whose
// requirements it introduces, because this screen knows nothing about any
// app, the same rule every label and help line here already follows.
test("the form opens with the engine's own summary", () => {
  render(
    <SetupForm
      sections={[{ name: "Datadog", tool: { ...tool, summary: "Datadog sends firing monitors." } }]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByText("Datadog sends firing monitors.")).toBeTruthy();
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
          name: "Datadog",
          tool: {
            ...tool,
            configured: false,
            requirements: [
              // DECLARED OUT OF ORDER on purpose: the form's grouping is its
              // own, not a property of how an app happened to list them.
              req({ field: "route_to", label: "Fallback seat", kind: "handle" }),
              req({ field: "site", label: "Datadog region", kind: "choice", connect: true }),
              req({ field: "handle_tag", label: "Owner tag key", kind: "text" }),
              req({ field: "api_key", label: "API key", kind: "secret", connect: true }),
            ],
          },
        },
      ]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );

  // Everything is here, which is the whole change: none of it is reachable
  // anywhere else.
  for (const label of ["Datadog region", "API key", "Fallback seat", "Owner tag key"]) {
    expect(screen.getByText(label)).toBeTruthy();
  }

  // And the connect fields lead, in the order the app declared them.
  const labels = [...document.querySelectorAll("label")].map((l) => l.textContent);
  expect(labels).toEqual(["Datadog region", "API key", "Fallback seat", "Owner tag key"]);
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
      label: "Datadog region",
      kind: "choice",
      connect: true,
      required: false,
      present,
      value: present ? "datadoghq.com" : undefined,
      // AND THE REGION'S OWN DEFAULT, which is what makes the two sides of
      // this test identical rather than one of them opening on a
      // placeholder: a connect form seeds the default, a settings form the
      // stored value, and with no default the first has nothing to show.
      default: "datadoghq.com",
      choices: [{ value: "datadoghq.com", label: "datadoghq.com" }],
    }),
    req({
      field: "api_key",
      label: "API key",
      kind: "secret",
      connect: true,
      secret_name: "DATADOG_API_KEY",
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
      secret_name: "DATADOG_WEBHOOK_TOKEN",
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
            name: "Datadog",
            tool: { ...tool, configured, requirements: requirements(configured) },
          },
        ]}
        title="Datadog"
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
// The console asks three things to connect Datadog. This engine also receives
// Datadog's deliveries and routes its alerts, so it has four more fields the
// console has no equivalent for, and all seven in one column made connecting
// an app read as filling in a configuration file.
test("only the connect fields are open, the rest are folded away", () => {
  const { baseElement } = render(
    <SetupForm
      sections={[
        {
          name: "Datadog",
          tool: {
            ...tool,
            requirements: [
              req({ field: "site", label: "Datadog region", kind: "choice", connect: true }),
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
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );

  const more = baseElement.querySelector("details.int-form-more") as HTMLDetailsElement;
  expect(more).toBeTruthy();
  expect(more.open).toBe(false);

  // The connect fields are in the form itself, not behind the disclosure.
  for (const label of ["Datadog region", "API key"]) {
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
          name: "Datadog",
          tool: {
            ...tool,
            requirements: [
              req({ field: "site", label: "Datadog region", kind: "choice", connect: true }),
            ],
          },
        },
      ]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(baseElement.querySelector("details.int-form-more")).toBeNull();
  expect(screen.getByText("Datadog region")).toBeTruthy();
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
          name: "Datadog",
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
      title="Datadog"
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
          name: "Datadog",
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
      title="Datadog"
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
            name: "Datadog",
            tool: {
              ...tool,
              configured,
              requirements: [{ ...enabled, value, present: false, default: declared }],
            },
          },
        ]}
        title="Datadog"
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
  render(<SetupForm sections={[]} title="Datadog" onClose={() => {}} onDone={() => {}} />);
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
          name: "Datadog",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({ field: "site", label: "Datadog region", kind: "choice", connect: true }),
              req({ field: "route_to", label: "Fallback seat", kind: "handle" }),
            ],
          },
        },
      ]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByText("Datadog region")).toBeTruthy();
  expect(screen.getByText("Fallback seat")).toBeTruthy();
});

// AN APP THAT DECLARES NONE shows all of them. Most apps' every field is part
// of connecting, and an empty form is worse than a long one.
test("an app with no connect fields declared shows the whole form", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Jira",
          tool: {
            ...tool,
            configured: false,
            requirements: [req({ field: "url", label: "Jira site", kind: "url" })],
          },
        },
      ]}
      title="Jira"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByText("Jira site")).toBeTruthy();
});

// THE BUTTON SAYS WHAT PRESSING IT DOES. A form of connection fields under a
// button reading "Save" is the wrong promise; so is "Connect" over a form of
// settings for an app that is already connected.
test("the button reads Connect before there is a connection and Save after", () => {
  const { unmount } = render(
    <SetupForm
      sections={[{ name: "Datadog", tool: { ...tool, configured: false } }]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByRole("button", { name: "Connect" })).toBeTruthy();
  unmount();

  render(
    <SetupForm
      sections={[{ name: "Datadog", tool: { ...tool, configured: true } }]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByRole("button", { name: "Save" })).toBeTruthy();
});

// A DEFAULT IS OFFERED WHERE THERE IS NOTHING, and only there.
//
// Datadog's region is US1 for most organizations, so "Choose one" makes
// everybody answer a question with an obvious answer. It is seeded into the
// FORM rather than assumed on the far side, so what is submitted is what was
// on screen.
test("a field with a default opens holding it", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Datadog",
          tool: {
            ...tool,
            configured: false,
            requirements: [
              req({
                field: "site",
                label: "Datadog region",
                kind: "choice",
                connect: true,
                default: "datadoghq.com",
                choices: [
                  { value: "datadoghq.com", label: "datadoghq.com" },
                  { value: "datadoghq.eu", label: "datadoghq.eu" },
                ],
              }),
            ],
          },
        },
      ]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByRole("combobox").textContent).toBe("datadoghq.com");
});

// AND NOT OVER AN ANSWER THIS COMPANY ALREADY GAVE. Offering the common value
// on top of a working setting quietly proposes changing it.
test("a field this company has answered keeps its answer", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Datadog",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({
                field: "site",
                label: "Datadog region",
                kind: "choice",
                connect: true,
                default: "datadoghq.com",
                present: true,
                choices: [
                  { value: "datadoghq.com", label: "datadoghq.com" },
                  { value: "datadoghq.eu", label: "datadoghq.eu" },
                ],
              }),
            ],
          },
        },
      ]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  // Empty: the form sends only what was touched, so an untouched field
  // carrying a stored value must not arrive pre-filled with the default.
  // NOT the first option, and not a value: an untouched field shows the
  // placeholder, which is the one state that says "nobody has answered this".
  expect(screen.getByRole("combobox").textContent).not.toBe("datadoghq.com");
});

// The description quotes the value, so it has to follow the value. A tag key
// changed to `owner` left the example reading `crewlet:…`, describing the
// setting the operator had just replaced.
test("fillTemplate fills a placeholder from what the form holds", () => {
  const said = fillTemplate(
    'A monitor tagged "{handle_tag}:<seat handle>" wakes that seat.',
    () => "owner",
  );
  expect(said).toBe('A monitor tagged "owner:<seat handle>" wakes that seat.');
});

// A blank optional field is not an absent setting: the engine reads the
// default, so that is what the sentence has to quote.
test("fillTemplate falls back to the default a blank field is read as", () => {
  expect(fillTemplate("tag {handle_tag}", () => "crewlet")).toBe("tag crewlet");
});

// Visibly unresolved rather than silently wrong: a template naming a field
// with neither a value nor a default is an authoring mistake.
test("fillTemplate leaves a placeholder nothing answers alone", () => {
  expect(fillTemplate("tag {nothing}", () => "")).toBe("tag {nothing}");
});

test("a place takes a digit in its name, and what a choice settles", () => {
  const resolve = (field: string, settled?: string) =>
    ({ key2: "k", "region.files": "eu-files" })[settled ? `${field}.${settled}` : field] ?? "";
  expect(fillTemplate("{key2} at {region.files}, {region.other}", resolve)).toBe(
    "k at eu-files, {region.other}",
  );
  expect(vendorLink("https://example.com/{region.files}/{key2}", resolve)).toBe(
    "https://example.com/eu-files/k",
  );
  expect(vendorLink("https://example.com/{region.other}", resolve)).toBe("");
});

test("fillTemplate passes text with no placeholder through unchanged", () => {
  expect(fillTemplate("plain words", () => "x")).toBe("plain words");
});

// A `{field}` reference follows the FIELD IT NAMES, across surfaces. Jira's
// site address cites `{org_id}`, which Atlassian asks once for the whole tool
// and keeps under the bare name. Resolved against the referring section, the
// lookup was `jira:org_id`, which nothing answers, so the link was dropped
// however much had been typed.
test("a link cites a shared field from another section", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Organization",
          tool: {
            ...tool,
            key: "atlassian",
            requirements: [
              req({
                field: "org_id",
                label: "Organization id",
                kind: "id",
                shared: true,
                present: true,
                value: "org-42",
              }),
            ],
          },
        },
        {
          name: "Jira",
          tool: {
            ...tool,
            key: "jira",
            requirements: [
              req({
                field: "url",
                label: "Jira site",
                kind: "url",
                hint: [
                  { text: "Find it under " },
                  { text: "App URLs", url: "https://admin.atlassian.com/o/{org_id}/product-urls" },
                  { text: "." },
                ],
              }),
            ],
          },
        },
      ]}
      title="Atlassian"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const link = screen.getByText("App URLs") as HTMLAnchorElement;
  expect(link.href).toBe("https://admin.atlassian.com/o/org-42/product-urls");
});

// AND STAYS UNLINKED UNTIL THERE IS ONE, which is the rule the organization
// id already set: a per-organization address with a hole in it opens the
// console's front door, somewhere a person then has to navigate out of.
//
// THE WORDS STAY. The name of the page is the useful half and is true
// whether or not this form can open it yet; dropping it left the sentence
// it ends ("Find the Jira site value under") stopping at nothing.
test("a link citing an unanswered field keeps its words and loses its anchor", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Jira",
          tool: {
            ...tool,
            key: "jira",
            requirements: [
              req({
                field: "url",
                label: "Jira site",
                kind: "url",
                hint: [
                  { text: "Find the Jira site value under " },
                  { text: "App URLs", url: "https://admin.atlassian.com/o/{org_id}/product-urls" },
                  { text: "." },
                ],
              }),
            ],
          },
        },
      ]}
      title="Atlassian"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.queryByRole("link", { name: "App URLs" })).toBeNull();
  expect(screen.getByText(/Find the Jira site value under App URLs\./)).toBeTruthy();
});

// A value SEVERAL surfaces share renders after them, not inside the first.
// Claimed by the first section, Atlassian's account email and API token sat
// inside Jira and pushed the Confluence site below them, so the two site
// addresses (one question asked twice) were split by two fields belonging to
// neither.
test("a value shared across surfaces renders after them", () => {
  const shared = [
    req({ field: "email", label: "Account email", shared: true, connect: true }),
    req({ field: "token", label: "API token", kind: "secret", shared: true, connect: true }),
  ];
  render(
    <SetupForm
      sections={[
        {
          name: "Jira",
          tool: {
            ...tool,
            key: "jira",
            requirements: [
              req({ field: "url", label: "Jira site", kind: "url", connect: true }),
              ...shared,
            ],
          },
        },
        {
          name: "Confluence",
          tool: {
            ...tool,
            key: "confluence",
            requirements: [
              req({ field: "url", label: "Confluence site", kind: "url", connect: true }),
              ...shared,
            ],
          },
        },
      ]}
      title="Atlassian"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const labels = screen.getAllByText(/^(Jira site|Confluence site|Account email|API token)$/);
  expect(labels.map((l) => l.textContent)).toEqual([
    "Jira site",
    "Confluence site",
    "Account email",
    "API token",
  ]);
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
          name: "Datadog",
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
      title="Datadog"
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
          name: "Datadog",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({ field: "webhook_token", label: "Shared token", kind: "secret", present: true }),
            ],
          },
        },
      ]}
      title="Datadog"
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
          name: "Datadog",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({ field: "webhook_token", label: "Shared token", kind: "secret", present: true }),
            ],
          },
        },
      ]}
      title="Datadog"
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

// The recommendation is an alternative to what the form asked for, so it is
// shown only where there is a credential to keep somewhere.
test("the secrets recommendation appears only on a form with a credential", () => {
  const { unmount } = render(
    <SetupForm
      sections={[
        {
          name: "Datadog",
          tool: {
            ...tool,
            requirements: [req({ field: "route_to", label: "Fallback seat", kind: "handle" })],
          },
        },
      ]}
      title="Datadog"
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
          name: "Datadog",
          tool: {
            ...tool,
            requirements: [req({ field: "webhook_token", label: "Shared token", kind: "secret" })],
          },
        },
      ]}
      title="Datadog"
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
// of the literal text `${ATLASSIAN_ORG_ID}` and opened a console page for an
// organization of that name.
test("a link built from a referenced field uses what the reference reads", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Organization",
          tool: {
            ...tool,
            key: "atlassian",
            requirements: [
              req({
                field: "org_id",
                label: "Organization id",
                kind: "id",
                shared: true,
                present: true,
                value: "${ATLASSIAN_ORG_ID}",
                resolved_value: "org-42",
              }),
              req({
                field: "api_key",
                label: "API key",
                kind: "secret",
                hint: [
                  { text: "From your " },
                  { text: "API keys", url: "https://admin.atlassian.com/o/{org_id}/api-keys" },
                  { text: "." },
                ],
              }),
            ],
          },
        },
      ]}
      title="Atlassian"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect((screen.getByText("API keys") as HTMLAnchorElement).href).toBe(
    "https://admin.atlassian.com/o/org-42/api-keys",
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
            key: "atlassian",
            requirements: [
              req({
                field: "org_id",
                label: "Organization id",
                kind: "id",
                shared: true,
                present: true,
                value: "${GONE}",
              }),
              req({
                field: "api_key",
                label: "API key",
                kind: "secret",
                hint: [
                  { text: "From your " },
                  { text: "API keys", url: "https://admin.atlassian.com/o/{org_id}/api-keys" },
                  { text: "." },
                ],
              }),
            ],
          },
        },
      ]}
      title="Atlassian"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.queryByRole("link", { name: "API keys" })).toBeNull();
});

/**
 * A per-seat app: each agent has its own app at the vendor, so each has its
 * own credentials and its own delivery route. Slack's shape, and the reason
 * this form has more than one section.
 */
const perSeatTool: SetupToolState = {
  key: "slack",
  configured: false,
  enabled: false,
  satisfied: false,
  form_complete: false,
  agents_waiting: [],
  seats_required: true,
  can_provision: false,
  requirements: [
    req({
      field: "typing_status",
      label: "Working indicator",
      kind: "choice",
      required: false,
      config_path: "integrations.slack.typing_status",
      choices: [{ value: "off", label: "Never" }],
    }),
  ],
  seats: [
    {
      handle: "sre-lead",
      name: "SRE Lead",
      satisfied: false,
      public_url: "https://engine.example.com/webhooks/slack/sre-lead",
      requirements: [
        req({
          field: "bot_token",
          label: "Bot token",
          kind: "secret",
          connect: true,
          seat: "sre-lead",
        }),
        req({
          field: "channel",
          label: "Default channel",
          required: false,
          seat: "sre-lead",
        }),
      ],
    },
    {
      handle: "builder",
      name: "Builder",
      satisfied: true,
      public_url: "https://engine.example.com/webhooks/slack/builder",
      requirements: [
        req({
          field: "bot_token",
          label: "Bot token",
          kind: "secret",
          connect: true,
          seat: "builder",
          present: true,
          resolved: true,
          value: "${BUILDER_SLACK_BOT_TOKEN}",
        }),
      ],
    },
  ],
};

function perSeatSections() {
  return [
    { name: "Slack", tool: perSeatTool },
    { name: "SRE Lead", tool: perSeatTool, seat: "sre-lead" },
    { name: "Builder", tool: perSeatTool, seat: "builder" },
  ];
}

// ONE FOLDED BLOCK PER AGENT.
//
// A per-seat app asks for the same credentials once per agent, so a company
// with ten agents opened a form with twenty inputs in one scroll and no way
// to see how many were left. Folded, the form opens as the roster it is:
// every agent named, each saying whether it is done.
test("a per-seat app gives every agent its own collapsible block", () => {
  const { baseElement } = render(
    <SetupForm sections={perSeatSections()} title="Slack" onClose={() => {}} onDone={() => {}} />,
  );
  const blocks = [...baseElement.querySelectorAll("details.int-seat-form")];
  expect(blocks.length).toBe(2);
  expect(screen.getByText("SRE Lead")).toBeDefined();
  expect(screen.getByText("Builder")).toBeDefined();

  // AND EACH SAYS WHETHER IT IS DONE, which is the answer a reader wants
  // before opening anything.
  expect(screen.getByText("Needs setup")).toBeDefined();
  expect(screen.getByText("Configured")).toBeDefined();

  // THE UNFINISHED ONE IS OPEN. A single-agent company opens straight into
  // its fields; a larger one opens on the agent with work left rather than
  // on all of them at once.
  expect((blocks[0] as HTMLDetailsElement).open).toBe(true);
  expect((blocks[1] as HTMLDetailsElement).open).toBe(false);
});

// NOBODY IS COMING TO DO THIS FOR YOU, said once, at the top.
//
// Where the seats are mandatory and this build has no pass that can create
// them, every block below is manual work, and a card with no roster looks
// exactly like an app with nothing to do.
test("an app the engine cannot provision says so before the blocks", () => {
  render(
    <SetupForm sections={perSeatSections()} title="Slack" onClose={() => {}} onDone={() => {}} />,
  );
  expect(
    screen.getByText(/Slack does not support automatic agent provisioning at the moment/),
  ).toBeDefined();
  // ONE LINE. What follows it is the roster of agents to configure, which
  // says the rest by being there.
  expect(screen.queryByText(/Configure a dedicated seat/)).toBeNull();
});

// THE DELIVERY ADDRESS IS IN THE MANIFEST, not beside it.
//
// A per-seat app's request URL is part of the app definition, so pasting the
// manifest sets it. A banner telling somebody to paste the same address by
// hand is a second instruction for a step the first one already did, and two
// instructions for one step is how one of them goes stale.
test("an agent's block does not ask for its delivery address twice", () => {
  const { baseElement } = render(
    <SetupForm sections={perSeatSections()} title="Slack" onClose={() => {}} onDone={() => {}} />,
  );
  const blocks = [...baseElement.querySelectorAll("details.int-seat-form")];
  expect(blocks[0]!.textContent).not.toContain("Paste that address");
  expect(blocks[0]!.textContent).not.toContain("/webhooks/slack/sre-lead");
});

// A SEAT'S OPTIONAL FIELD STAYS WITH ITS SEAT.
//
// Gathered into the form's shared "More settings" fold, an agent's optional
// fields lost the one thing that said whose they were: a three-agent company
// showed three identical "Default channel" boxes in one list.
test("an agent's optional field is inside that agent's block", () => {
  const { baseElement } = render(
    <SetupForm sections={perSeatSections()} title="Slack" onClose={() => {}} onDone={() => {}} />,
  );
  const blocks = [...baseElement.querySelectorAll("details.int-seat-form")];
  expect(blocks[0]!.textContent).toContain("Default channel");
  // ONCE, AND ONLY THERE. Gathered at the foot of the form it appeared per
  // agent with nothing saying whose each one was.
  expect(screen.getAllByText("Default channel").length).toBe(1);
  expect(blocks[1]!.textContent).not.toContain("Default channel");

  // AND THE COMPANY'S OWN FIELD IS NOT INSIDE ANYBODY'S BLOCK: it is one
  // setting for the whole app, not a question about an agent.
  expect(screen.getByText("Working indicator")).toBeDefined();
  for (const block of blocks) {
    expect(block.textContent).not.toContain("Working indicator");
  }
});

// A CLOSED BLOCK IS STILL A BLOCK SOMEBODY CAN OPEN.
test("an agent's block opens when its summary is clicked", () => {
  const { baseElement } = render(
    <SetupForm sections={perSeatSections()} title="Slack" onClose={() => {}} onDone={() => {}} />,
  );
  const blocks = [...baseElement.querySelectorAll("details.int-seat-form")];
  const closed = blocks[1] as HTMLDetailsElement;
  expect(closed.open).toBe(false);
  closed.open = true;
  fireEvent(closed, new Event("toggle"));
  expect(
    (baseElement.querySelectorAll("details.int-seat-form")[1] as HTMLDetailsElement).open,
  ).toBe(true);
});

// THE APP AN AGENT IS BUILT FROM, offered rather than described.
//
// Slack issues the credential that creates an app by hand, so an operator
// usually builds each agent's app themselves. Told only where to click, they
// were reproducing seventeen scopes and five event subscriptions from a
// documentation table, and one of them wrong is a bot that installs, reports
// success and sees an empty workspace.
test("an agent's block offers the manifest its app is built from", () => {
  const withManifest = {
    ...perSeatTool,
    seats: [{ ...perSeatTool.seats![0]!, manifest: '{\n  "display_information": {}\n}' }],
  };
  const { baseElement } = render(
    <SetupForm
      sections={[{ name: "SRE Lead", tool: withManifest, seat: "sre-lead" }]}
      title="Slack"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const block = baseElement.querySelector("details.int-seat-form");
  // NOT "for SRE Lead": the block this sits in is that agent's and carries
  // their name two lines above, so repeating it says nothing and pushes the
  // words that do off the end of a narrow form.
  expect(block?.textContent).toContain("App manifest");
  expect(block?.textContent).not.toContain("App manifest for");
  expect(baseElement.querySelector(".int-manifest-text")?.textContent).toContain(
    "display_information",
  );
  // INSIDE THE AGENT'S OWN BLOCK, because a per-seat app has one manifest
  // per agent and they differ by exactly the request URL that decides whose
  // mentions arrive where.
  expect(block?.querySelector(".int-manifest")).not.toBeNull();
});

// A SEAT WITH NO MANIFEST OFFERS NOTHING, rather than an empty box to paste.
// The request URL is built from the company's public address, so without one
// there is no app definition worth pasting.
test("an agent with no manifest is offered no manifest", () => {
  const { baseElement } = render(
    <SetupForm
      sections={[{ name: "SRE Lead", tool: perSeatTool, seat: "sre-lead" }]}
      title="Slack"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(baseElement.querySelector(".int-manifest")).toBeNull();
  expect(screen.queryByText(/App manifest/)).toBeNull();
});

// COPYING IT IS ONE CLICK, because it is forty lines nobody selects by hand.
test("the manifest can be copied", async () => {
  const written: string[] = [];
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText: (t: string) => (written.push(t), Promise.resolve()) },
  });
  const manifest = '{\n  "display_information": {"name": "SRE Lead"}\n}';
  const withManifest = {
    ...perSeatTool,
    seats: [{ ...perSeatTool.seats![0]!, manifest }],
  };
  render(
    <SetupForm
      sections={[{ name: "SRE Lead", tool: withManifest, seat: "sre-lead" }]}
      title="Slack"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.click(screen.getByText("Copy"));
  expect(written).toEqual([manifest]);
});

// A MISSING MANIFEST SAYS WHY.
//
// The field below it tells the operator to paste one, so a block with nothing
// in it is an instruction pointing at what is not there. Both causes, a
// company with no public address and a role name past Slack's app-name cap,
// are one edit away from fixed and neither is guessable.
test("an agent with no manifest is told why not", () => {
  const noted = {
    ...perSeatTool,
    seats: [
      {
        ...perSeatTool.seats![0]!,
        manifest_note:
          "no manifest yet: set `api.external_url` in this node's Tier A file to the address this agent's app delivers to, and restart the node",
      },
    ],
  };
  const { baseElement } = render(
    <SetupForm
      sections={[{ name: "SRE Lead", tool: noted, seat: "sre-lead" }]}
      title="Slack"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByText(/No app manifest for SRE Lead yet/)).toBeDefined();
  expect(screen.getByText(/api.external_url/)).toBeDefined();
  // AND NO EMPTY BOX to copy nothing out of.
  expect(baseElement.querySelector(".int-manifest")).toBeNull();
});

// A MANIFEST OUTRANKS ITS OWN ABSENCE. Both rendered would be a block saying
// it has nothing while showing it.
test("a seat carrying a manifest shows no missing-manifest note", () => {
  const both = {
    ...perSeatTool,
    seats: [
      {
        ...perSeatTool.seats![0]!,
        manifest: '{\n  "display_information": {}\n}',
        manifest_note: "should not be shown",
      },
    ],
  };
  render(
    <SetupForm
      sections={[{ name: "SRE Lead", tool: both, seat: "sre-lead" }]}
      title="Slack"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.queryByText(/No app manifest/)).toBeNull();
  expect(screen.getByText(/App manifest/)).toBeDefined();
});

// COPYING THE MANIFEST DOES NOT OPEN IT.
//
// The button sits in the disclosure's summary, where copying is one click
// from a folded block rather than two. A click there toggles the disclosure on
// its way through, so an operator who only wanted the text got the forty
// lines they were copying instead of it.
test("copying the manifest does not toggle its disclosure", () => {
  const written: string[] = [];
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText: (t: string) => (written.push(t), Promise.resolve()) },
  });
  const manifest = '{\n  "display_information": {"name": "SRE Lead"}\n}';
  const withManifest = {
    ...perSeatTool,
    seats: [{ ...perSeatTool.seats![0]!, manifest }],
  };
  const { baseElement } = render(
    <SetupForm
      sections={[{ name: "SRE Lead", tool: withManifest, seat: "sre-lead" }]}
      title="Slack"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const fold = baseElement.querySelector("details.int-manifest") as HTMLDetailsElement;
  expect(fold.open).toBe(false);
  // THE DEFAULT IS CANCELLED, which is the actual mechanism: fireEvent
  // reports what dispatchEvent did, and jsdom does not implement a
  // summary's toggle, so asserting `fold.open` afterwards would pass
  // whether or not anything prevented it.
  const dispatched = fireEvent.click(screen.getByText("Copy"));
  expect(written).toEqual([manifest]);
  expect(dispatched).toBe(false);
});

// ONE SAVE IS ONE WRITE, and only for what changed.
//
// seed() fills the form from what the engine reports, and payloadFor sent
// every value it found, so every configured section was submitted whether or
// not anybody touched it. Each POST is a revision and an epoch: nothing on
// the write path compares a submitted value against what is stored, and the
// activation advances unconditionally. Editing one seat of a three-seat app
// wrote three revisions.
test("only the section that changed is written", async () => {
  const writes: string[] = [];
  const spy = stubFetch((url, init) => {
    if (init?.method === "POST") writes.push(url);
    return new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 });
  });
  const seat = (handle: string) => ({
    name: handle,
    seat: handle,
    tool: {
      ...tool,
      configured: true,
      requirements: [],
      // A PER-SEAT APP asks its questions per seat, so the requirements
      // live on the seat rather than on the tool.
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
      sections={[seat("ceo"), seat("cto"), seat("swe")]}
      title="Slack"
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
          name: "GitLab",
          tool: {
            ...tool,
            configured: true,
            requirements: [
              req({
                field: "url",
                label: "Instance",
                kind: "url",
                present: true,
                value: "https://gitlab.example.com",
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
  fireEvent.click(screen.getByRole("button", { name: /Save|Connect/ }));
  await eventually(() => expect(screen.getByText(/Nothing to submit/)).toBeTruthy());
  const posts = spy.mock.calls.filter(
    ([, init]) => (init as RequestInit | undefined)?.method === "POST",
  );
  expect(posts).toHaveLength(0);
});

// A SAVE SAYS IT SAVED. The title and the button branch on whether this is a
// connection or an edit, and the toast did not, so a form headed "Datadog
// settings", submitted with a Save button, confirmed with "Datadog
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
            name: "Datadog",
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
        title="Datadog"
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
    expect(screen.getAllByText(/Datadog settings saved/).length).toBeGreaterThan(0),
  );
  expect(screen.queryAllByText(/Datadog connected/)).toHaveLength(0);
});

// A SAVE THAT LEAVES THE FORGE RELAY REFUSING SAYS SO, naming the field, while
// the form is in view. Mutation: drop the forge_held toast and this goes red.
test("a save the Forge relay will refuse names the field that clears it", async () => {
  const held =
    "Forge relay events for Jira are refused until integrations.jira.url is replaced by cloud_id (with site_url)";
  stubFetch(
    () =>
      new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [], forge_held: held }), {
        status: 201,
      }),
  );
  render(
    <ToastProvider>
      <SetupForm
        sections={[
          {
            name: "Datadog",
            tool: {
              ...tool,
              configured: true,
              requirements: [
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
        title="Datadog"
        onClose={() => {}}
        onDone={() => {}}
      />
    </ToastProvider>,
  );
  choose(screen.getByLabelText("Fallback seat"), /sre-lead/);
  fireEvent.click(screen.getByRole("button", { name: /Save|Connect/ }));
  await eventually(() =>
    expect(
      screen.getAllByText(/integrations\.jira\.url is replaced by cloud_id/).length,
    ).toBeGreaterThan(0),
  );
});

// A REFUSAL NEVER HIDES BEHIND THE FOLD.
//
// The disclosure is closed in both directions on purpose (a settings form
// that sprang open because a field inside it was unset would differ from the
// connect form), and it opens when a submission is refused for something
// inside it. That was true of exactly one error code. The ordinary refusal, a
// config validation listing the values it will not accept, went to the banner
// with the fold shut: a Datadog operator read
// `integrations.datadog.route_to required value missing` over a form with no
// such input on it, because the field is real, required, and behind "More
// settings" with nothing saying so.
test("a refusal opens the fold hiding the field it names", async () => {
  stubFetch(() =>
    engineJson(
      {
        error: "invalid_config",
        detail:
          "integrations.datadog.route_to required value missing: name the " +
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
          name: "Datadog",
          tool: {
            ...tool,
            requirements: [
              req({
                field: "site",
                label: "Datadog region",
                kind: "choice",
                connect: true,
                required: false,
                config_path: "integrations.datadog.site",
              }),
              req({
                field: "api_key",
                label: "API key",
                kind: "secret",
                connect: true,
                config_path: "integrations.datadog.api_key",
              }),
              // FOLDED, because it declares no `connect`. Optional to the form
              // so the refusal comes from the engine. The config path is what
              // the refusal is joined on, so it has to be the one it sends.
              req({
                field: "route_to",
                label: "Fallback seat",
                kind: "handle",
                required: false,
                config_path: "integrations.datadog.route_to",
              }),
            ],
          },
        },
      ]}
      title="Datadog"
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
        detail: "integrations.datadog.api_key required value missing: give a key",
      },
      422,
    ),
  );
  const { baseElement } = render(
    <SetupForm
      sections={[
        {
          name: "Datadog",
          tool: {
            ...tool,
            requirements: [
              req({
                field: "api_key",
                label: "API key",
                kind: "secret",
                connect: true,
                config_path: "integrations.datadog.api_key",
              }),
              req({
                field: "route_to",
                label: "Fallback seat",
                kind: "handle",
                required: false,
                config_path: "integrations.datadog.route_to",
              }),
            ],
          },
        },
      ]}
      title="Datadog"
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
// GitHub's organization token is the pair this exists for. Stated `required`
// it blocked a connect that needed nothing: a hand-minted personal access
// token demanded before anything worked. Stated optional it let the API store
// "cover every repository in the organization" with nothing able to register
// the hook, which is a company one apply later holding a demand it cannot
// meet.
const gated: SetupRequirement = {
  field: "token",
  label: "Organization token",
  kind: "secret",
  config_path: "integrations.github.token",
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
// two of them apart: `internal/atlassian` offers Cloud and Data Center and
// distinguishes them as "Crewlet reads your sites and creates each agent's
// account" against "Self-hosted. Give each product's address and its own
// token." The form accepted that sentence and drew it nowhere, because a
// native `<option>` holds one line, so an operator chose between two
// deployments of the same vendor by their names alone.
test("a choice's hint is drawn beside it, not dropped", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Atlassian",
          tool: {
            ...tool,
            key: "atlassian",
            requirements: [
              req({
                field: "deployment",
                label: "Which Atlassian",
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
      title="Atlassian"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.click(screen.getByLabelText(/Which Atlassian/));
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
    key: "github",
    configured: true,
    requirements: [
      {
        field: "provisioning.org_webhook",
        label: "Which GitHub activity should reach your agents",
        kind: "choice",
        config_path: "integrations.github.provisioning.org_webhook",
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
      sections={[{ name: "GitHub", tool: coverage }]}
      title="GitHub"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.queryByText("Organization token")).toBeNull();

  choose(screen.getByLabelText(/Which GitHub activity/), /Every repository in acme/);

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
      sections={[{ name: "Datadog", tool }]}
      title="Datadog"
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
// A form may narrow its choices (GitHub's coverage question offers two of
// the three modes its config accepts), and a company already holding the
// dropped one must not open the form to find a different answer selected,
// and then save it. Without this the select matches nothing, and dropping the
// placeholder would silently show the first option instead.
test("a value the choices do not contain is shown as itself", () => {
  const narrowed: SetupToolState = {
    ...tool,
    key: "github",
    configured: true,
    requirements: [
      {
        field: "provisioning.org_webhook",
        label: "Which GitHub activity should reach your agents",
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
      sections={[{ name: "GitHub", tool: narrowed }]}
      title="GitHub"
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
    key: "github",
    configured: true,
    requirements: [
      {
        field: "provisioning.org_webhook",
        label: "Which GitHub activity should reach your agents",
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
      sections={[{ name: "GitHub", tool: coverage }]}
      title="GitHub"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  choose(baseElement.querySelector(".crewlet-select__trigger") as HTMLElement, /Every repository/);

  const labels = [...baseElement.querySelectorAll("label")].map((l) => l.textContent ?? "");
  const token = labels.findIndex((t) => t.startsWith("Organization token"));
  const choice = labels.findIndex((t) => t.startsWith("Which GitHub activity"));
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
    key: "github",
    configured: true,
    requirements: [
      {
        field: "provisioning.org_webhook",
        label: "Which GitHub activity should reach your agents",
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
      sections={[{ name: "GitHub", tool: coverage }]}
      title="GitHub"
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
      sections={[{ name: "Datadog", tool }]}
      title="Datadog"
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
  const reason = "The Datadog application key was refused by Datadog.";
  render(
    <SetupForm
      sections={[{ name: "Datadog", tool: held }]}
      title="Datadog"
      rotate={reason}
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByRole("form", { name: "Replace the Datadog key" })).toBeTruthy();
  expect(screen.getByText(reason)).toBeTruthy();
  expect(
    screen.getByText("Create a new token in Datadog, paste it here and save. No restart needed."),
  ).toBeTruthy();
  // THE SAME FIELDS as the settings form: nothing is filtered away.
  expect(screen.getByLabelText(/Fallback seat/)).toBeTruthy();
  cleanup();

  // AND A TOOL NOTHING HAS CONFIGURED HAS NOTHING TO ROTATE: the form is
  // the connect form whatever asked for it.
  render(
    <SetupForm
      sections={[{ name: "Datadog", tool }]}
      title="Datadog"
      rotate={reason}
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByRole("form", { name: "Connect Datadog" })).toBeTruthy();
  expect(screen.queryByText(reason)).toBeNull();
});

// A SURFACE'S HEADING ONLY TELLS SURFACES APART. A per-seat app's one company
// group sits under the form's own "Connect Slack", so a heading naming
// Slack again said the vendor twice; a sheet setting up two surfaces names
// each, as a real subheading in the words as written.
test("a sheet names its company group only when it holds more than one", () => {
  const companyField = req({
    field: "signing_secret",
    label: "Signing secret",
    kind: "secret",
    connect: true,
  });
  const slack = { ...perSeatTool, requirements: [...perSeatTool.requirements, companyField] };
  const one = render(
    <SetupForm
      sections={[
        { name: "Slack", tool: slack },
        { name: "SRE Lead", tool: slack, seat: "sre-lead" },
      ]}
      title="Slack"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(one.baseElement.querySelector(".int-section")).toBeNull();
  // Mutation: drop the group count from the condition and the heading is back.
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
    req({ field: "site", label: "Datadog site", config_path: "integrations.datadog.site" }),
    req({
      field: "api_key",
      label: "API key",
      kind: "secret",
      checkable: true,
      connect: true,
      config_path: "integrations.datadog.api_key",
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
  const { checks } = stubCheck({ outcome: "works", summary: "Datadog accepted the key." });
  render(
    <SetupForm
      sections={[{ name: "Datadog", tool: checkable }]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText("Datadog site"), { target: { value: "datadoghq.eu" } });
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: " dd-key-1 " } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));

  const verdict = await screen.findByText("Datadog accepted the key.");
  expect(checks).toEqual([
    {
      path: "/setup/integrations/datadog/verify",
      body: { field: "api_key", value: "dd-key-1", values: { site: "datadoghq.eu" } },
    },
  ]);
  expect(
    verdict.closest(".crewlet-status")?.querySelector(".crewlet-status-dot--success"),
  ).toBeTruthy();
  // THE WHOLE SENTENCE, wrapped: a verdict's remedy is at its end.
  expect(verdict.closest(".crewlet-status")?.classList.contains("crewlet-status--wrap")).toBe(true);
});

// A SEAT'S KEY IS CHECKED AS THAT SEAT'S. A per-seat app's credential belongs
// to one agent, so the engine has to be told which one to read the rest from.
test("a key check in an agent's section names the seat", async () => {
  const { checks } = stubCheck({ outcome: "works", summary: "Slack accepted the token." });
  const slack: SetupToolState = {
    ...perSeatTool,
    seats: perSeatTool.seats?.map((seat) =>
      seat.handle === "sre-lead"
        ? {
            ...seat,
            requirements: seat.requirements.map((r) =>
              r.field === "bot_token" ? { ...r, checkable: true } : r,
            ),
          }
        : seat,
    ),
  };
  render(
    <SetupForm
      sections={[
        { name: "Slack", tool: slack },
        { name: "SRE Lead", tool: slack, seat: "sre-lead" },
      ]}
      title="Slack"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText("Bot token"), { target: { value: "xoxb-1" } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));
  await screen.findByText("Slack accepted the token.");
  expect(checks).toEqual([
    {
      path: "/setup/integrations/slack/verify",
      body: { field: "bot_token", value: "xoxb-1", seat: "sre-lead" },
    },
  ]);
});

// A REFUSAL IS NEVER DRAWN AS SUCCESS. The engine's own sentence says what the
// app said, and its tone has to say it too, or a refused key reads as a green
// light to a reader who skims.
test("a refused key shows the app's reason in the danger tone", async () => {
  stubCheck({
    outcome: "refused",
    summary: "Datadog refused the key.",
    facts: [{ label: "Datadog said", value: "403 Forbidden" }],
  });
  render(
    <SetupForm
      sections={[{ name: "Datadog", tool: checkable }]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "dd-bad" } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));

  const verdict = await screen.findByText("Datadog refused the key.");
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
      sections={[{ name: "Datadog", tool: checkable }]}
      title="Datadog"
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
      sections={[{ name: "Datadog", tool: checkable }]}
      title="Datadog"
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
  stubCheck({ outcome: "works", summary: "Datadog accepted the key." });
  render(
    <SetupForm
      sections={[{ name: "Datadog", tool: checkable }]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const box = screen.getByLabelText("API key");
  fireEvent.change(box, { target: { value: "dd-key-1" } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));
  await screen.findByText("Datadog accepted the key.");

  fireEvent.change(box, { target: { value: "dd-key-12" } });
  expect(screen.queryByText("Datadog accepted the key.")).toBeNull();
});

// NO TEST THE ENGINE WOULD HAVE TO FAKE. A credential the engine cannot check
// without acting on it is not marked checkable, and the form offers nothing.
test("a requirement that is not checkable has no key check", () => {
  stubCheck({ outcome: "works", summary: "unused" });
  render(
    <SetupForm
      sections={[
        {
          name: "Datadog",
          tool: {
            ...checkable,
            requirements: checkable.requirements.map((r) => ({ ...r, checkable: false })),
          },
        },
      ]}
      title="Datadog"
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
  const note = "Slack proves it with the first event it sends.";
  render(
    <SetupForm
      sections={[
        {
          name: "Datadog",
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
      title="Datadog"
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
          name: "Cloudflare",
          tool: {
            ...tool,
            requirements: [
              req({
                field: "api_token",
                label: "Provisioner token",
                kind: "secret",
                connect: true,
                secret_name: "CLOUDFLARE_API_TOKEN",
                hint: [
                  { text: "An account API token that can create tokens, from your " },
                  {
                    text: "account API tokens page",
                    url: "https://dash.cloudflare.com/profile/api-tokens",
                  },
                  { text: "." },
                ],
                more: [
                  {
                    text: "Account permissions: Account API Tokens: Edit and Account Settings: Read.",
                  },
                ],
              }),
            ],
          },
        },
      ]}
      title="Cloudflare"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const line = screen.getByText(/that can create tokens, from your/);
  expect(line.querySelectorAll("br")).toHaveLength(0);
  expect(line.textContent?.replace("\u2060", "")).toBe(
    "An account API token that can create tokens, from your account API tokens page (opens in a new tab).",
  );
  within(line).getByRole("link", { name: /^account API tokens page/ });
  const help = line.closest(".int-help") as HTMLElement;
  fireEvent.click(within(help).getByRole("button", { name: "More" }));
  expect(help.textContent).toContain("Account permissions: Account API Tokens: Edit");
});

// THE ONE RISK IS SAID ONCE, ABOVE THE FIRST FIELD, in the warning tone, even
// when two sections carry it. Mutation: drop the de-duplication.
test("a tool's caution is a warning above the first field, said once", () => {
  const cautioned: SetupToolState = {
    ...checkable,
    caution: {
      title: "This key administers IAM for your whole Organization",
      body: "Keep its expiry short and rotate it before it ends.",
    },
  };
  render(
    <SetupForm
      sections={[
        { name: "Organization", tool: { ...cautioned, key: "atlassian" } },
        { name: "Jira", tool: { ...cautioned, key: "jira" } },
      ]}
      title="Atlassian"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const titles = screen.getAllByText("This key administers IAM for your whole Organization");
  expect(titles).toHaveLength(1);
  const callout = titles[0]!.closest(".crewlet-callout") as HTMLElement;
  expect(callout.className).toContain("warning");
  const firstField = screen.getAllByLabelText("API key")[0]!;
  expect(
    callout.compareDocumentPosition(firstField) & Node.DOCUMENT_POSITION_FOLLOWING,
  ).toBeTruthy();
});

/** A tool whose form carries Setup steps: three of them, a link and two grants. */
function stepsTool(configured: boolean, finished = configured): SetupToolState {
  return {
    ...tool,
    key: "scaleway",
    configured,
    form_complete: finished,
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
        text: [{ text: "Attach one policy to it, with:" }],
        grants: ["IAMApplicationManager", "ProjectReadOnly"],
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
      sections={[{ name: "Scaleway", tool: stepsTool(configured, finished) }]}
      title="Scaleway"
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
  "Attach one policy to it, with:IAMApplicationManagerProjectReadOnly",
  "Paste the keys here and test them.",
];

// OPEN WHILE CONNECTING, beside the form in its own landmark, numbered with
// links and grants, taking no focus. Mutation: default it to put away.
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

// REPLACING A KEY says the reason first, keeps the caution, and puts the steps
// away. Mutation: open the steps on a rotation.
test("a key replacement says its reason first, keeps the caution and puts the steps away", () => {
  render(
    <SetupForm
      sections={[
        {
          name: "Scaleway",
          tool: {
            ...stepsTool(true),
            caution: { title: "This key administers IAM", body: "Keep its expiry short." },
          },
        },
      ]}
      title="Scaleway"
      rotate="Scaleway refused the secret key."
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByRole("heading", { name: "Replace the Scaleway key" })).toBeTruthy();
  const reason = screen.getByText("Scaleway refused the secret key.");
  const caution = screen.getByText("This key administers IAM");
  expect(reason.compareDocumentPosition(caution) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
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
      sections={[{ name: "Datadog", tool: checkable }]}
      title="Datadog"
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
      sections={[{ name: "Datadog", tool: checkable }]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText("API key"), { target: { value: "dd-key-1" } });
  fireEvent.click(screen.getByRole("button", { name: "Test key" }));
}

/** The term and detail of every pair a result draws, in order. */
function pairs(): string[][] {
  return Array.from(document.querySelectorAll(".int-key-check dl > div")).map((pair) => [
    pair.querySelector("dt")?.textContent ?? "",
    pair.querySelector("dd")?.textContent ?? "",
  ]);
}

const scalewayWorks: SetupVerdict = {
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
  stubCheck(scalewayWorks);
  renderCheckable();
  const answer = await screen.findByText(scalewayWorks.summary);
  expect(answer.closest(".crewlet-status")?.textContent?.trim()).toBe(scalewayWorks.summary);
  expect(pairs()).toEqual([
    ["Application", "crewlet-provisioner"],
    ["Projects", "3"],
    ["Expires", "2027-11-04"],
  ]);
  expect(screen.queryByRole("button", { name: "Details" })).toBeNull();

  const callouts = Array.from(document.querySelectorAll(".int-verdict .crewlet-callout"));
  expect(callouts).toHaveLength(2);
  for (const [i, warning] of (scalewayWorks.warnings ?? []).entries()) {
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
  const list = document.querySelector(".int-key-check dl") as HTMLElement;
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
    facts: [{ label: "AWS said", value: "Access denied" }],
    warnings: [
      { action: "Run the CloudShell block again." },
      { title: "The trust anchor must hold this certificate.", action: "Run it again." },
    ],
  });
  renderCheckable();
  await screen.findByText("The stack is out of date.");
  expect(pairs()).toEqual([["AWS said", "Access denied"]]);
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

// AN ANSWER WITH NOTHING BEHIND IT DRAWS NOTHING BEHIND IT: an outage that said
// only its status, and an unchecked field, leave no empty block under the
// control. Mutation: always render the block and the query finds it.
test("a result with no facts or warnings draws only its status", async () => {
  stubCheck({ outcome: "unchecked", summary: "It is proved when it is pasted." });
  renderCheckable();
  await screen.findByText("It is proved when it is pasted.");
  expect(document.querySelector(".int-verdict")).toBeNull();
});

// A LONG RESULT NEVER MOVES THE CONTROL: the status sits beside the button and
// everything else on a line below them. Mutation: nest the body in the status's
// box and the block becomes the button's flex sibling on the first line.
test("a result's facts and warnings stand on their own line below the control", async () => {
  stubCheck(scalewayWorks);
  renderCheckable();
  await screen.findByText(scalewayWorks.summary);
  const check = document.querySelector(".int-key-check") as HTMLElement;
  expect(Array.from(check.children).map((c) => c.className.split(" ")[0])).toEqual([
    "crewlet-btn",
    "int-verdict-status",
    "int-verdict",
  ]);
});

/**
 * Two keys the app checks together, the way the engine declares Datadog's:
 * the application key carries the one check, made with the region and the
 * API key, and the API key has no test of its own.
 */
const together: SetupToolState = {
  ...tool,
  requirements: [
    req({
      field: "site",
      label: "Datadog region",
      kind: "choice",
      default: "datadoghq.com",
      choices: [
        { value: "datadoghq.com", label: "datadoghq.com" },
        { value: "datadoghq.eu", label: "datadoghq.eu" },
      ],
      config_path: "integrations.datadog.provisioning.site",
    }),
    req({
      field: "api_key",
      label: "API key",
      kind: "secret",
      connect: true,
      check_note: "It is tested together with the application key.",
      config_path: "integrations.datadog.provisioning.api_key",
    }),
    req({
      field: "app_key",
      label: "Application key",
      kind: "secret",
      checkable: true,
      check_with: ["site", "api_key"],
      connect: true,
      config_path: "integrations.datadog.provisioning.app_key",
    }),
  ],
};

function renderTogether() {
  render(
    <SetupForm
      sections={[{ name: "Datadog", tool: together }]}
      title="Datadog"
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

// ONE TEST FOR KEYS CHECKED TOGETHER, after the last of them, and none beside
// the API key. Mutation: draw a control per checkable field and ignore
// check_with, and the control is named "Test key" and this goes red.
test("keys checked together share one test, placed after the application key", () => {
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
      path: "/setup/integrations/datadog/verify",
      body: {
        field: "app_key",
        value: "fake-app",
        values: { site: "datadoghq.com", api_key: "fake-api" },
      },
    },
  ]);
  expect(document.querySelectorAll(".int-key-check .crewlet-status")).toHaveLength(1);
});

// A FAILURE NAMES THE KEY THAT FAILED, in the engine's words and the danger
// tone. Mutation: drop the shared control and there is nothing to press.
test("a failed shared test names the failing key", async () => {
  const detail = "The API key is valid, but Datadog refused the application key.";
  stubCheck({
    outcome: "refused",
    summary: detail,
    facts: [{ label: "Datadog said", value: "Forbidden" }],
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
// included, though the result is drawn under the application key. Mutation:
// clear only the edited field's own result and the API key edit leaves it.
test("editing either key clears the shared result", async () => {
  const detail = "Datadog refused the API key.";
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

// A HELD KEY STAYS WHEN ITS BOX IS LEFT EMPTY, said under the test control
// until something is typed. Mutation: drop the caption's condition on the
// box being empty and it stays beside a typed key.
test("an empty box over a held key says the stored key stays", () => {
  stubCheck({ outcome: "works", summary: "unused" });
  render(
    <SetupForm
      sections={[
        {
          name: "Datadog",
          tool: {
            ...together,
            requirements: together.requirements.map((r) =>
              r.field === "app_key" ? { ...r, present: true } : r,
            ),
          },
        },
      ]}
      title="Datadog"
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
          name: "Datadog",
          tool: {
            ...tool,
            requirements: [
              ...tool.requirements,
              req({
                field: "site",
                label: "Site",
                connect: true,
                config_path: "integrations.datadog.site",
              }),
            ],
          },
        },
      ]}
      title="Datadog"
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

// A SURFACE THE COMPANY GIVES TO A CREWLET SERVICE IS LEFT OUT, said once, so
// the validator's conflict is never the first a reader hears of it. Mutation:
// keep held sections on the form and Confluence's field renders and is sent.
test("a surface held by a Crewlet service is left off the form and said once", async () => {
  const spy = stubFetch(
    () => new Response(JSON.stringify({ revision_id: "r", wrote_secrets: [] }), { status: 201 }),
  );
  const org: SetupToolState = {
    ...tool,
    key: "atlassian",
    requirements: [
      req({
        field: "org_id",
        label: "Organization ID",
        kind: "id",
        connect: true,
        config_path: "integrations.atlassian.org_id",
      }),
    ],
  };
  const confluence: SetupToolState = {
    ...tool,
    key: "confluence",
    held_by: "doclet",
    requirements: [
      req({
        field: "space",
        label: "Confluence space",
        connect: true,
        config_path: "integrations.confluence.space",
      }),
      req({
        field: "webhook_secret",
        label: "Webhook secret",
        kind: "secret",
        mintable: true,
        config_path: "integrations.confluence.webhook_secret",
      }),
    ],
  };
  render(
    <SetupForm
      sections={[
        { name: "Atlassian", tool: org },
        { name: "Confluence", tool: confluence },
      ]}
      title="Atlassian"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.queryByLabelText(/Confluence space/)).toBeNull();
  expect(screen.getAllByText(/Doclet is this company.s knowledge base/)).toHaveLength(1);
  fireEvent.change(screen.getByLabelText(/Organization ID/), { target: { value: "org-1" } });
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  await eventually(() => expect(sent(spy)).toBeDefined());
  const posts = spy.mock.calls.filter(([, init]) => String(init?.method ?? "GET") === "POST");
  expect(posts.map(([input]) => new URL(String(input), "http://engine.test").pathname)).toEqual([
    "/setup/integrations/atlassian/inputs",
  ]);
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
          "integrations.datadog.site required value missing: the region your account is in\n" +
          "knowledge.backend conflicting settings: something else",
      },
      400,
    ),
  );
  render(
    <SetupForm
      sections={[
        {
          name: "Datadog",
          tool: {
            ...tool,
            requirements: [
              ...tool.requirements,
              req({
                field: "site",
                label: "Site",
                connect: true,
                required: false,
                config_path: "integrations.datadog.site",
              }),
            ],
          },
        },
      ]}
      title="Datadog"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: /Connect|Save/ }));
  const field = screen.getByLabelText(/^Site/);
  await eventually(() => expect(field.getAttribute("aria-invalid")).toBe("true"));
  const banner = document.querySelector(".crewlet-callout--danger");
  expect(banner?.textContent).toMatch(/knowledge.backend/);
  expect(banner?.textContent).not.toMatch(/integrations.datadog.site/);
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
        sections={[{ name: "Datadog", tool }]}
        title="Datadog"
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
    key: "atlassian",
    requirements: [
      req({
        field: "org_id",
        label: "Organization ID",
        kind: "id",
        connect: true,
        config_path: "integrations.atlassian.org_id",
      }),
      req({
        field: "api_key",
        label: "Organization key",
        kind: "secret",
        connect: true,
        config_path: "integrations.atlassian.api_key",
      }),
    ],
  };
  render(
    <SetupForm
      sections={[
        { name: "Atlassian", tool: org },
        { name: "Jira", tool: { ...tool, key: "jira", held_by: "worklet", requirements: [] } },
      ]}
      title="Atlassian"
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
          name: "Datadog",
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
      title="Datadog"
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
          name: "Datadog",
          tool: {
            ...tool,
            requirements: [
              req({
                field: "site",
                label: "Site",
                connect: true,
                config_path: "integrations.datadog.site",
              }),
              req({
                field: "region",
                label: "Region",
                connect: true,
                config_path: "integrations.datadog.region",
              }),
            ],
          },
        },
      ]}
      title="Datadog"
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
  fireEvent.change(site, { target: { value: "datadoghq.eu" } });
  expect(site.closest(".field")?.textContent).not.toContain("Fill this in to continue.");
  expect(screen.getByText("One answer is not filled in yet.")).toBeDefined();
  fireEvent.change(screen.getByLabelText(/^Region/), { target: { value: "eu1" } });
  expect(baseElement.textContent).not.toContain("not filled in yet");
});

/** Google Cloud before anything is saved: a key Crewlet makes first, and a live block. */
const googleCloud: SetupToolState = {
  key: "google_cloud",
  configured: false,
  enabled: false,
  satisfied: false,
  form_complete: false,
  agents_waiting: [],
  inbound_path: "",
  requirements: [
    req({
      field: "identity_project",
      label: "Identity project ID",
      kind: "id",
      config_path: "integrations.google_cloud.provisioning.identity_project",
      default: "crewlet-nimbus-cda2",
      connect: true,
    }),
    req({
      field: "federation_key",
      label: "Federation key",
      kind: "secret",
      mintable: true,
      mint_first: true,
      config_path: "integrations.google_cloud.provisioning.federation_key",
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
      sections={[{ name: "Google Cloud", tool: googleCloud }]}
      title="Google Cloud"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const callout = (await screen.findByText("Crewlet could not make the setup block's key")).closest(
    ".crewlet-callout",
  );
  expect(callout?.textContent).toContain(said);
});

test("Google Cloud's key is made as the form opens, and its block follows the typed project", async () => {
  const held: SetupToolState = {
    ...googleCloud,
    requirements: googleCloud.requirements.map((r) =>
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
            detail: "This is not a Google Cloud project ID.",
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
    const [tool, setTool] = useState(googleCloud);
    return (
      <SetupForm
        sections={[{ name: "Google Cloud", tool }]}
        title="Google Cloud"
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
    expect(screen.getByText("This is not a Google Cloud project ID.")).toBeTruthy(),
  );
  expect(screen.queryByText(/IDENTITY=/)).toBeNull();
});
