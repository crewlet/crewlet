/**
 * The outline of the screen the page context carries: what is on screen,
 * named as the person reads it, and never what a field holds.
 */

import { afterEach, describe, expect, test, vi } from "vitest";
import {
  ASSISTANT_PAGE_VIEW_MAX_BYTES,
  ASSISTANT_PAGE_VIEW_MAX_NODES,
  type AssistantViewNode,
} from "~/contract/assistant.ts";
import { pageContextFits, wireBytes } from "~/protocol/assistantWire.ts";
import { SCREEN_SCROLL_ID } from "~/lib/scroller.ts";
import {
  actionRevision,
  applyPageAction,
  pageSnapshot,
  resetPageContextForTest,
  setFramePage,
} from "./context.ts";
import { PRIVATE_ATTRIBUTE } from "./fields.ts";
import { buildPageView, withView } from "./view.ts";

/** A main pane drawn from `html`, and the outline of it. */
function outline(html: string, around = "") {
  document.body.innerHTML = `${around}<main id="main">${html}</main>`;
  return buildPageView(document.getElementById("main"));
}

/** An empty text field's entry, with whatever else it says. */
function field(name: string, more: Partial<AssistantViewNode> = {}): AssistantViewNode {
  return { role: "field", name, field: "text", filled: false, ...more };
}

afterEach(() => {
  document.body.innerHTML = "";
  resetPageContextForTest();
});

describe("the screen's outline", () => {
  test("names each control as the screen labels it, and a field's state, never its value", () => {
    const view = outline(`
      <h1>Google Cloud</h1>
      <form aria-label="Connect Google Cloud">
        <label for="project">Project ID</label>
        <input id="project" required value="acme-prod-4471" />
        <label for="region">Region</label>
        <select id="region"><option value="">Pick one</option><option value="eu">eu</option></select>
        <label><input type="checkbox" checked /> Read only</label>
        <textarea aria-label="Notes">launch plan for acme</textarea>
        <details><summary>More settings</summary><p>Atlas reads</p></details>
        <button type="submit">Connect</button>
        <button type="button" disabled>Cancel</button>
      </form>`);
    expect(view.nodes).toEqual([
      { role: "heading", name: "Google Cloud", level: 1 },
      { role: "section", name: "Connect Google Cloud" },
      { role: "field", name: "Project ID", field: "text", filled: true, required: true, depth: 1 },
      { role: "field", name: "Region", field: "choice", filled: false, depth: 1 },
      { role: "field", name: "Read only", field: "check", filled: true, depth: 1 },
      { role: "field", name: "Notes", field: "text", filled: true, depth: 1 },
      { role: "button", name: "More settings", depth: 1 },
      { role: "button", name: "Connect", depth: 1 },
      { role: "button", name: "Cancel", disabled: true, depth: 1 },
    ]);
    const sent = JSON.stringify(view);
    expect(sent).not.toContain("acme-prod-4471");
    expect(sent).not.toContain("launch plan");
  });

  // A SOURCE THAT SAYS NOTHING NAMES NOTHING, and the next is asked. Mutation:
  // take the first source there is, blank or not.
  test.each<[string, string, AssistantViewNode]>([
    [
      "a control with a blank aria-label by its text",
      `<button aria-label=" ">Save</button>`,
      { role: "button", name: "Save" },
    ],
    [
      "a control by the text of a part with a blank aria-label",
      `<button><b aria-label="">Save</b></button>`,
      { role: "button", name: "Save" },
    ],
    [
      "a control that draws no words by its title",
      `<button title="Close"><svg></svg></button>`,
      { role: "button", name: "Close" },
    ],
    [
      "a field by the text of what it lists, whose aria-label is blank",
      `<p id="n" aria-label="">Account</p><input aria-labelledby="n" aria-label="Number" />`,
      field("Account"),
    ],
    [
      "a field with a blank aria-label by its label",
      `<label for="f">Account</label><input id="f" aria-label=" " />`,
      field("Account"),
    ],
    [
      "a field by the text of a label with a blank aria-label",
      `<label for="f" aria-label="">Account</label><input id="f" placeholder="acme" />`,
      field("Account"),
    ],
    [
      "a field whose label draws no words by its placeholder",
      `<label for="f"><svg></svg></label><input id="f" placeholder="Account" />`,
      field("Account"),
    ],
    [
      "a field with a blank placeholder by its title",
      `<input placeholder="" title="Account" />`,
      field("Account"),
    ],
    [
      "a section with a blank aria-label by its legend",
      `<fieldset aria-label=" "><legend>Account</legend></fieldset>`,
      { role: "section", name: "Account" },
    ],
    [
      "an error that says nothing by its description",
      `<input aria-label="Account" aria-invalid="true" aria-errormessage="e" aria-describedby="d" />
       <p id="e"> </p><p id="d">No such account</p>`,
      field("Account", { error: "No such account" }),
    ],
  ])("names %s", (_invariant, html, node) => {
    expect(outline(html).nodes).toEqual([node]);
  });

  // Mutation: read a label or a legend by its text before its own aria-label,
  // or name a button by the label over it.
  test("takes what a label or a legend calls itself, and a button's own words", () => {
    const view = outline(`
      <label for="seat" aria-label="Seat">Which seat runs it?</label><input id="seat" />
      <fieldset><legend aria-label="Logo">Logo, square</legend>
        <label for="logo">Picture</label><button id="logo">Upload</button></fieldset>`);
    expect(view.nodes).toEqual([
      field("Seat"),
      { role: "section", name: "Logo" },
      { role: "button", name: "Upload", depth: 1 },
    ]);
  });

  test("never reads a secret field's text or anything the page marks private", () => {
    const view = outline(`
      <label for="pw">Service account key</label>
      <input id="pw" type="password" value="hunter2-secret" />
      <label for="tok">API token</label>
      <input id="tok" name="api_token" value="tok-123456" />
      <div ${PRIVATE_ATTRIBUTE}><p role="status">Key fingerprint 9f:aa:01</p><button>Reveal</button></div>`);
    expect(view.nodes).toEqual([
      { role: "field", name: "Service account key", field: "secret", filled: true },
      { role: "field", name: "API token", field: "secret", filled: true },
    ]);
    const sent = JSON.stringify(view);
    for (const secret of ["hunter2", "tok-123456", "9f:aa:01", "Reveal"]) {
      expect(sent).not.toContain(secret);
    }
  });

  test("skips what is hidden", () => {
    const view = outline(`
      <button>Shown</button>
      <button hidden>Hidden attribute</button>
      <div aria-hidden="true"><button>Aria hidden</button></div>
      <div style="display: none"><button>Not displayed</button></div>
      <div style="visibility: hidden"><button>Invisible</button></div>
      <div inert><button>Inert</button></div>
      <div role="dialog" aria-label="Hidden attribute" hidden><h2>Hidden</h2></div>
      <div role="dialog" aria-label="Not displayed" style="display: none"><h2>Hidden</h2></div>`);
    expect(view.nodes).toEqual([{ role: "button", name: "Shown" }]);
  });

  // HIDDEN WITH WHAT HOLDS IT, as the rest of the page is, though a query finds
  // both. Mutation: ask one only whether it is drawn itself.
  test("skips a notice's control and a dialog that something hidden holds", () => {
    const view = outline(`
      <div role="alert">Not saved
        <p aria-hidden="true"><button>Aria hidden</button></p><p inert><button>Inert</button></p>
        <p><button>Save again</button></p>
      </div>
      <div aria-live="polite">Draft kept <p inert><a href="#draft">Inert</a></p></div>
      <div aria-hidden="true"><div role="dialog" aria-label="Aria hidden"><h2>Hidden</h2></div></div>
      <div inert><div role="dialog" aria-label="Inert"><h2>Hidden</h2></div></div>`);
    expect(view.nodes).toEqual([
      { role: "alert", name: "Not saved Save again" },
      { role: "button", name: "Save again" },
      { role: "notice", name: "Draft kept" },
    ]);
  });

  test("puts an open dialog first, and leaves out the assistant's own panel", () => {
    const view = outline(
      `<h1>Integrations</h1><button>Disconnect</button>`,
      `<div role="dialog" aria-label="Disconnect Google Cloud?">
         <p role="alert">Agents lose access at once.</p><button>Disconnect</button>
       </div>
       <aside class="panel"><div role="dialog" aria-label="Ask Crewlet"><button>Send</button></div></aside>`,
    );
    const again = buildPageView(document.getElementById("main"), document.querySelector(".panel"));
    expect(view.nodes[0]).toEqual({ role: "dialog", name: "Disconnect Google Cloud?" });
    expect(again.nodes).toEqual([
      { role: "dialog", name: "Disconnect Google Cloud?" },
      { role: "alert", name: "Agents lose access at once.", depth: 1 },
      { role: "button", name: "Disconnect", depth: 1 },
      { role: "heading", name: "Integrations", level: 1 },
      { role: "button", name: "Disconnect" },
    ]);
  });

  test("marks the current tab and step, a field's error, and a notice", () => {
    const view = outline(`
      <div role="tablist"><button role="tab" aria-selected="true">Setup</button><button role="tab" aria-selected="false">Access</button></div>
      <ol aria-label="Steps"><li>Done, Create a service account</li><li aria-current="step">Grant roles</li><li>Connect</li></ol>
      <div class="crewlet-callout">Grant the role in the Google Cloud console first.</div>
      <label for="p">Project ID</label>
      <input id="p" aria-invalid="true" aria-errormessage="perr" />
      <span id="perr">Enter the project's ID, not its name</span>`);
    expect(view.nodes).toEqual([
      { role: "tab", name: "Setup", current: true },
      { role: "tab", name: "Access" },
      { role: "section", name: "Steps" },
      { role: "step", name: "Done, Create a service account", depth: 1 },
      { role: "step", name: "Grant roles", current: true, depth: 1 },
      { role: "step", name: "Connect", depth: 1 },
      { role: "notice", name: "Grant the role in the Google Cloud console first." },
      {
        role: "field",
        name: "Project ID",
        field: "text",
        filled: false,
        error: "Enter the project's ID, not its name",
      },
    ]);
  });

  // A ROW THAT DRAWS A STEPPER IS NO STEP ITSELF: its link and its controls are
  // the row's, and the steps its stepper's, under that stepper's name, since
  // several follow each other. Mutation: ask a list for a mark anywhere in it.
  test("takes a list's items for steps only where one of its own is marked", () => {
    const view = outline(`
      <ul>
        <li><a href="#ada">Ada: reading a file</a>
          <ol aria-label="Ada's turn"><li>Context</li><li aria-current="step">Execute</li></ol></li>
        <li><a href="#bo">Bo: planning</a>
          <ol aria-label="Bo's turn"><li><button aria-current="step">Context</button></li><li>Execute</li></ol></li>
      </ul>`);
    expect(view.nodes).toEqual([
      { role: "link", name: "Ada: reading a file" },
      { role: "section", name: "Ada's turn" },
      { role: "step", name: "Context", depth: 1 },
      { role: "step", name: "Execute", current: true, depth: 1 },
      { role: "link", name: "Bo: planning" },
      { role: "section", name: "Bo's turn" },
      { role: "step", name: "Context", current: true, depth: 1 },
      { role: "step", name: "Execute", depth: 1 },
    ]);
  });

  // PAST THE ENGINE'S DEEPEST ENTRY the whole question is refused. Mutation:
  // give a step the depth it is drawn at.
  test("puts no step deeper than the engine takes", () => {
    const steps = `<ol><li aria-current="step">Connect</li></ol>`;
    const nested = Array.from({ length: 9 }).reduce<string>(
      (inner) => `<section aria-label="Section">${inner}</section>`,
      steps,
    );
    expect(outline(nested).nodes.at(-1)).toEqual({
      role: "step",
      name: "Connect",
      current: true,
      depth: 8,
    });
  });

  // A LIST'S OPTIONS ARE NOT ITS VALUE. Mutation: call a list filled for the
  // words it draws.
  test("says a list of options is filled only once one is chosen", () => {
    const list = (chosen: boolean) =>
      `<div role="listbox" aria-label="Region"><div role="option" aria-selected="${chosen}">Europe</div></div>`;
    expect(outline(list(false)).nodes).toEqual([field("Region", { field: "choice" })]);
    expect(outline(list(true)).nodes).toEqual([field("Region", { field: "choice", filled: true })]);
  });

  test("is bounded, and says so when it left entries out", () => {
    const many = Array.from(
      { length: ASSISTANT_PAGE_VIEW_MAX_NODES + 20 },
      (_, i) => `<a href="#${i}">Link ${i}</a>`,
    );
    const counted = outline(many.join(""));
    expect(counted.nodes).toHaveLength(ASSISTANT_PAGE_VIEW_MAX_NODES);
    expect(counted.trimmed).toBe(true);

    const long = Array.from(
      { length: 80 },
      (_, i) => `<h2>${"Section heading ".repeat(15)}${i}</h2>`,
    );
    const sized = outline(long.join(""));
    expect(wireBytes(sized)).toBeLessThanOrEqual(ASSISTANT_PAGE_VIEW_MAX_BYTES);
    expect(sized.trimmed).toBe(true);

    expect(outline(`<button>One</button>`).trimmed).toBeUndefined();
  });

  // A CONTAINER'S WORDS ARE READ ONLY WHERE THEY MAKE A NOTICE: read at every
  // one, each element's words would be read again for every container around
  // it. Mutation: read them before asking whether the container is a notice.
  test("reads the words of no container but a notice", () => {
    document.body.innerHTML = `<main id="main"><div><section><ul><li><p><button>Act</button></p></li></ul></section></div></main>`;
    const read = vi.spyOn(Node.prototype, "childNodes", "get");
    const view = buildPageView(document.getElementById("main"));
    const readOf = read.mock.contexts.map((node) => (node as Element).tagName);
    read.mockRestore();
    expect(view.nodes).toEqual([{ role: "button", name: "Act" }]);
    expect(readOf).toEqual(["BUTTON"]);
  });
});

// LEFT OUT WHOLE, however the outline comes to what is in it. A walk down the
// page stops at the subtree's root, but a dialog, a label, a notice's control,
// a step's mark and what an id names are found past that root, at any depth
// below it.
describe("a private subtree", () => {
  const kept = (html: string) => `<div ${PRIVATE_ATTRIBUTE}><div>${html}</div></div>`;

  // Mutation: ask what an id, a label or a query finds only for its own mark,
  // or ask a legend, a step or what a field holds nothing.
  test.each<[string, string, AssistantViewNode[]]>([
    [
      "holds no dialog of the page's",
      `<button>Refresh</button>
       ${kept(`<div role="alertdialog" aria-label="PRIVATE ask"><p>PRIVATE</p><button>PRIVATE act</button></div>`)}`,
      [{ role: "button", name: "Refresh" }],
    ],
    [
      "gives no name and no error to what points into it by id",
      `${kept(`<p id="who">PRIVATE account</p><p id="why">PRIVATE reason</p>`)}
       <section aria-labelledby="who" aria-label="Sign-in">
         <input aria-labelledby="who" placeholder="Account" aria-invalid="true" aria-errormessage="why" />
         <input aria-label="Region" aria-invalid="true" aria-describedby="why" />
         <button aria-labelledby="who">Continue</button>
       </section>`,
      [
        { role: "section", name: "Sign-in" },
        field("Account", { error: "Invalid", depth: 1 }),
        field("Region", { error: "Invalid", depth: 1 }),
        { role: "button", name: "Continue", depth: 1 },
      ],
    ],
    [
      "labels no field outside it",
      `${kept(`<label for="a">PRIVATE account</label><label for="b">PRIVATE region</label>`)}
       <label for="a">Account</label><input id="a" />
       <input id="b" placeholder="Region" />`,
      [field("Account"), field("Region")],
    ],
    [
      "keeps its controls out of the alert, live region or callout around it",
      `<div role="alert">Sign-in failed ${kept(`<button>PRIVATE one</button>`)} <button>Try again</button></div>
       <div aria-live="polite">Waiting ${kept(`<input aria-label="PRIVATE two" />`)} <a href="#help">Help</a></div>
       <div class="crewlet-callout">Read only ${kept(`<a href="#three">PRIVATE three</a>`)}</div>`,
      [
        { role: "alert", name: "Sign-in failed Try again" },
        { role: "button", name: "Try again" },
        { role: "notice", name: "Waiting Help" },
        { role: "link", name: "Help" },
        { role: "notice", name: "Read only" },
      ],
    ],
    [
      "names no section where it is the legend",
      `<fieldset><legend ${PRIVATE_ATTRIBUTE}>PRIVATE key</legend><button>Rotate</button></fieldset>`,
      [{ role: "button", name: "Rotate" }],
    ],
    [
      "makes a list no list of steps, and marks none of one's current",
      `<ol><li><button>Connect</button></li><li>${kept(`<span aria-current="step">PRIVATE</span>`)}</li></ol>
       <ol><li aria-current="step">Grant roles</li><li>Connect ${kept(`<b aria-current="step">PRIVATE</b>`)}</li>
         <li ${PRIVATE_ATTRIBUTE}>PRIVATE step</li></ol>`,
      [
        { role: "button", name: "Connect" },
        { role: "step", name: "Grant roles", current: true },
        { role: "step", name: "Connect" },
      ],
    ],
    [
      "fills no field whose value only it shows",
      `<button role="combobox" aria-label="Account">${kept("PRIVATE account")}</button>
       <div role="radiogroup" aria-label="Plan">${kept(`<input type="radio" checked /> PRIVATE`)}</div>
       <select aria-label="Region"><option value="eu" ${PRIVATE_ATTRIBUTE} selected>PRIVATE</option></select>`,
      [
        field("Account", { field: "choice" }),
        field("Plan", { field: "choice" }),
        field("Region", { field: "choice" }),
      ],
    ],
  ])("%s", (_invariant, html, nodes) => {
    expect(outline(html).nodes).toEqual(nodes);
  });

  // ONE QUESTION WHEREVER THE WALK STARTS: what holds the page is asked as what
  // holds a dialog or a notice's control is. Mutation: outline the page without
  // asking what holds it.
  test.each([PRIVATE_ATTRIBUTE, "inert", `aria-hidden="true"`])(
    "or a hidden one holds no page: %s on the page, or around it",
    (mark) => {
      for (const [around, own] of [
        [mark, ""],
        ["", mark],
      ]) {
        document.body.innerHTML = `<div ${around}><main id="main" ${own}>
          <h1>Unseen</h1><div role="alert">Unseen <button>Unseen</button></div></main></div>`;
        expect(buildPageView(document.getElementById("main"))).toEqual({ nodes: [] });
      }
    },
  );

  // EVERY ELEMENT OF A PAGE IN TURN, so a way in that no case above names is
  // caught wherever this page has one, and so is a word lost beside a subtree.
  // Mutation: ask what an id, a label or a query finds only for its own mark.
  test("leaves the outline the page has without it, whichever element it is", () => {
    const page = `
      <h1>Integrations</h1>
      <div><p id="about">Google Cloud</p><p><span id="wrong">No such project</span></p></div>
      <form aria-labelledby="about">
        <div><label for="project">Project ID</label></div>
        <input id="project" placeholder="acme" aria-invalid="true" aria-errormessage="wrong" />
        <label><b>Read only</b> <input type="checkbox" /></label>
        <label for="region">Region</label>
        <select id="region"><option value="">Any</option><option value="eu" selected>Europe</option></select>
        <label for="seat">Seat</label><button id="seat" role="combobox"><b><i>Ada</i></b></button>
        <div role="radiogroup" aria-label="Plan"><p><input type="radio" checked /></p><p><input type="radio" /></p></div>
        <fieldset><legend><b>Key</b></legend><p><button title="New key">Rotate</button></p></fieldset>
      </form>
      <ol aria-label="Setup"><li><a href="#roles">Roles</a></li><li><b><i aria-current="step">Connect</i></b></li></ol>
      <ul><li><a href="#ada">Ada</a><ol><li><button aria-current="step">Execute</button></li><li>Review</li></ol></li></ul>
      <div role="alert"><b>Not saved</b><p><span><button>Save again</button></span></p></div>
      <div class="crewlet-callout"><b>Paused</b><p><a href="#why"><b>See why</b></a></p></div>
      <div><div role="dialog" aria-label="Disconnect"><h2>Sure?</h2><p><button>Yes</button></p></div></div>`;
    expect(outline(page).nodes).toHaveLength(22);
    const main = () => document.getElementById("main")!;
    const elements = main().querySelectorAll("*").length;
    for (let i = 0; i < elements; i++) {
      outline(page);
      const el = main().querySelectorAll("*")[i]!;
      el.setAttribute(PRIVATE_ATTRIBUTE, "");
      const marked = buildPageView(main());
      el.remove();
      expect(marked, el.outerHTML).toEqual(buildPageView(main()));
    }
  });
});

describe("reading the screen", () => {
  test("every page answers a screen read, and what it sends carries the screen as drawn now", () => {
    setFramePage({
      screen: "integrations",
      title: "Integrations › Google Cloud",
      path: ["company", "integrations", "gcp"],
      params: { kind: "gcp" },
      query: {},
    });
    document.body.innerHTML = `<div id="${SCREEN_SCROLL_ID}"><button type="submit">Connect</button></div>`;
    const context = pageSnapshot()!.context;
    expect(context.accepts).toEqual(["page.read"]);
    const read = applyPageAction({
      correlation_id: "r",
      action: "page.read",
      payload: {},
      source_revision: actionRevision("page.read"),
    });
    expect(read.outcome).toBe("applied");
    // THE SCREEN MOVED UNDER THE REGISTRY: the outline is read when it is sent.
    document.querySelector("button")!.textContent = "Save";
    const sent = withView(pageSnapshot()!.context);
    expect(sent.view?.nodes).toEqual([{ role: "button", name: "Save" }]);
    expect(pageContextFits(sent)).toBe(true);
    expect(actionRevision("page.read")).toBe(context.action_revisions?.["page.read"]);
  });
});
