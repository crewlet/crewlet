/**
 * The node editor.
 *
 * What these protect: Apply records the form as ONE operation and a refusal
 * keeps the form open with its reason; closing a changed form asks first,
 * whichever field changed, and one Escape closes only the question; a field
 * for a tool is drawn only where the company connected the tool, with the
 * consequences a seat's code access carries said beside it; the engine's problems sit beside the fields they name; and no
 * credential, masked or referenced, reaches the page.
 */

import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";
import type { CompanyDocument, ConfigRole } from "~/protocol/index.ts";
import type { Fleet, FleetMember, FleetsAnswer } from "~/protocol/fleets.ts";
import { COMPANY_KEY, type NodeKey } from "./model/keys.ts";
import { locate } from "./model/draft.ts";
import type { BuilderState } from "./model/reducer.ts";
import { fixtureCompany } from "./model/testkit.ts";
import { builderReducer, INITIAL_BUILDER } from "./model/reducer.ts";
import { ACKNOWLEDGEMENT_TEXT } from "./dialogParts.tsx";
import type { EditorSectionName } from "./BuilderContext.tsx";
import { NodeEditor } from "./NodeEditor.tsx";
import { renderInBuilder, type HarnessOptions } from "./viewTestkit.tsx";
import {
  checkWithProblems,
  checkWithWarnings,
  keyedState,
  problemAt,
  scopedState,
  warningAt,
} from "./testState.ts";
import { Callout } from "@crewlethq/ui";
import { AVATAR_CHARACTERS } from "~/contract/avatar.ts";
import { drawnClasses, isDrawnAs } from "~/testing.tsx";
import { PEOPLED_DESK, withDesks } from "~/routes/settings/integrations/moduleFixtures.ts";
import { engineAnswer, stubEngine } from "~/test/settingsScreen.tsx";
import { afterMicrotasks } from "~/test/settle.ts";
import { ADMIN_VIEWER } from "~/test/viewer.ts";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function edit(
  state: BuilderState,
  key: NodeKey,
  options: HarnessOptions = {},
  section?: EditorSectionName,
) {
  const onClose = vi.fn();
  const view = renderInBuilder(
    state,
    <NodeEditor nodeKey={key} section={section} onClose={onClose} />,
    options,
  );
  return { ...view, onClose };
}

/** A label's accessible name, whether or not it says "(optional)" after the text. */
const labelled = (label: string) =>
  new RegExp(`^${label.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}( \\(optional\\))?$`);
const field = (label: string) => screen.getByLabelText(labelled(label));
const type = (label: string, value: string) =>
  fireEvent.change(field(label), { target: { value } });
/** Pick an option, which is how every choice on this form is made. */
const choose = (label: string, option: string | RegExp) => {
  fireEvent.click(field(label));
  fireEvent.mouseDown(screen.getByRole("option", { name: option }));
};
/**
 * The alert a control's own description points at, or null.
 *
 * The contract rather than the markup: a field's refusal is the one a screen
 * reader reads after its name, so what is asserted is that the control points
 * at it, not which element happens to hold it.
 */
function errorOf(control: HTMLElement): HTMLElement | null {
  for (const id of (control.getAttribute("aria-describedby") ?? "").split(" ")) {
    const node = id ? document.getElementById(id) : null;
    if (node?.getAttribute("role") === "alert") return node;
  }
  return null;
}
const apply = () => fireEvent.click(screen.getByRole("button", { name: "Apply" }));
/** Open one of the editor's tabs, by its label (a marker may follow it in the name). */
const tab = (label: string) =>
  fireEvent.click(screen.getByRole("tab", { name: new RegExp(`^${label}`) }));
/** The agent's profile icon picker, opened from the head. */
const openIcon = () => fireEvent.click(screen.getAllByRole("button", { name: /profile icon/ })[0]!);

/**
 * Whether Apply refuses a press, which is `aria-disabled` rather than the
 * native attribute: a natively disabled button takes no focus and no hover,
 * so the reason it cannot be pressed would be unreachable by exactly the
 * reader who needs it. The design system's Button soft-disables and links the
 * reason with `aria-describedby`.
 */
const applyRefuses = (): boolean =>
  screen.getByRole("button", { name: "Apply" }).getAttribute("aria-disabled") === "true";

/**
 * The reason DRAWN in the sheet's foot, as opposed to the copy Apply points
 * at with `aria-describedby`, which is out of view so that a reader who tabs
 * straight to the control hears it there rather than only at the other end of
 * the band. A query by text alone finds both, so the drawn one is the one the
 * button does not name.
 */
const shownReason = (text: string): HTMLElement => {
  const announced = new Set(
    (screen.getByRole("button", { name: "Apply" }).getAttribute("aria-describedby") ?? "").split(
      " ",
    ),
  );
  return screen.getAllByText(text).find((el) => !announced.has(el.id))!;
};
const seatData = (state: BuilderState, key: NodeKey): ConfigRole => {
  const found = locate(state.draft, key);
  if (found?.kind !== "seat") throw new Error(`no seat ${key}`);
  return found.node.data;
};

/** The fixture company with every tool a seat's fields depend on connected. */
function connected(): CompanyDocument {
  const doc = fixtureCompany();
  doc.providers = { llm: { fast: {}, smart: {} }, llm_order: ["smart", "fast"] };
  doc.integrations = {
    ...doc.integrations,
    github: { enabled: true, webhook_secret: "__redacted__" },
    slack: {},
  };
  doc.units![0]!.roles![1] = {
    name: "Dev",
    goal: "Build",
    mcp_env: { tracker: { TOKEN: "__redacted__", URL: "${TRACKER_URL}" } },
    sandbox: { env: { KEY: "__redacted__" }, max_turns: 40 },
    code: { access: "review" },
    integrations: {
      github: {
        app_slug: "acme-dev",
        private_key: "${DEV_GITHUB_KEY}",
        webhook_secret: "__redacted__",
      },
      slack: {
        bot_token: "Bearer sk-live-${SUFFIX}",
        signing_secret: "${DEV_SLACK_SECRET}",
      },
    },
  };
  return doc;
}

describe("applying", () => {
  test("Apply records every changed field as one operation and closes the editor", () => {
    const view = edit(keyedState(fixtureCompany()), "seat:dev");
    type("Name", "Developer");
    type("Goal", "Ship");
    apply();
    const state = view.state();
    expect(state.log.ops).toHaveLength(1);
    expect(state.log.ops[0]).toMatchObject({ type: "edit", target: "seat:dev" });
    expect(seatData(state, "seat:dev")).toMatchObject({ name: "Developer", goal: "Ship" });
    expect(view.onClose).toHaveBeenCalledTimes(1);
  });

  // A seat's project and space are its OWN keys, vendor-neutral, and mean
  // something on Worklet and Doclet, which a company that connected nothing
  // runs. Written under `integrations:` they were a block the engine does not
  // have, and the save was refused.
  test("a seat's project and space are offered on the engine's own backends and written on the seat", () => {
    const view = edit(keyedState(fixtureCompany()), "seat:dev");
    tab("Work");
    type("Tracker project", "OPS");
    type("Knowledge space", "DOCS");
    apply();
    const data = seatData(view.state(), "seat:dev");
    expect(data).toMatchObject({ project: "OPS", space: "DOCS" });
    expect(data.integrations).toBeUndefined();
  });

  test("a company that runs no tracker or knowledge base says so instead of offering a project or a space", () => {
    const doc = fixtureCompany();
    doc.tracker = { backend: "none" };
    doc.knowledge = { backend: "none" };
    edit(keyedState(doc), "unit:engineering");
    tab("Work");
    expect(screen.queryByLabelText(labelled("Tracker project"))).toBeNull();
    expect(screen.queryByLabelText(labelled("Knowledge space"))).toBeNull();
    expect(screen.getByText("No work tracker is set up.")).toBeDefined();
    expect(screen.getByText("No knowledge base is set up.")).toBeDefined();
  });

  test("an untouched form records nothing and closes without asking", () => {
    const view = edit(keyedState(fixtureCompany()), "seat:dev");
    apply();
    expect(view.state().log.ops).toHaveLength(0);
    expect(view.onClose).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("alertdialog", { name: "Discard your changes?" })).toBeNull();
    expect(view.onClose).toHaveBeenCalledTimes(2);
  });

  test("a refused edit stays open with the reducer's reason, and nothing is recorded", () => {
    // Before the company has loaded, the reducer records nothing against it:
    // the company's form is the one with a node to open on an empty draft.
    const view = edit(INITIAL_BUILDER, COMPANY_KEY);
    // A company with no name yet is named, not renamed: nothing to acknowledge.
    type("Company name", "Acme");
    apply();
    expect(view.onClose).not.toHaveBeenCalled();
    expect(screen.getByText(/has not loaded yet/)).toBeDefined();
    expect(view.state().log.ops).toHaveLength(0);
  });

  test("a read-only builder applies nothing", () => {
    const view = edit(keyedState(fixtureCompany()), "seat:dev", { readOnly: true });
    expect(applyRefuses()).toBe(true);
    expect(screen.getByText("Read-only right now.")).toBeDefined();
    view.unmount();
  });

  // THE BANNER SAYS THESE FIELDS ARE FOR READING, so every one of them is: a
  // box that still takes typing makes the form dirty, asks whether to discard
  // work that was never going anywhere, and reads as a save the builder lost.
  test("every field of a read-only editor is for reading, the company's and a unit's type included", () => {
    const readOnly = { readOnly: true };
    const enabled = () =>
      ["textbox", "combobox", "checkbox"]
        .flatMap((role) => screen.queryAllByRole(role))
        .filter((el) => !(el as HTMLInputElement).disabled)
        .map((el) => el.getAttribute("aria-label") ?? el.id);

    edit(keyedState(fixtureCompany()), COMPANY_KEY, readOnly);
    expect(field("Company name")).toBeDefined();
    expect(enabled()).toEqual([]);
    cleanup();

    edit(keyedState(fixtureCompany()), "unit:engineering", readOnly);
    expect(screen.getByRole("group", { name: labelled("Type") })).toBeDefined();
    expect(enabled()).toEqual([]);
    cleanup();

    edit(keyedState(connected()), "seat:dev", readOnly);
    expect(enabled()).toEqual([]);
  });
});

// A LEAD'S DRAFT OF ONE UNIT (`model/scope.ts`): the company's name and
// the unit's own lead are outside what they lead, and say so where they are
// drawn; everything else about the unit, and a unit inside it, is theirs.
describe("a lead's draft of one unit", () => {
  const disabled = (el: HTMLElement) =>
    (el as HTMLInputElement).disabled || el.getAttribute("aria-disabled") === "true";

  test("the company's name is for reading, with the reason", () => {
    edit(scopedState(fixtureCompany(), "engineering"), COMPANY_KEY);
    expect(disabled(field("Company name"))).toBe(true);
    expect(applyRefuses()).toBe(true);
    expect(
      shownReason(
        "The company's name and settings are not part of Engineering: changing them takes Admin access.",
      ),
    ).toBeDefined();
  });

  test("the unit's own lead is fixed, and a unit inside it chooses its own", () => {
    edit(scopedState(fixtureCompany(), "engineering"), "unit:engineering");
    tab("Leadership");
    expect(disabled(field("Reports to"))).toBe(true);
    expect(
      screen.getByText(
        "Engineering's own lead decides who may change it, so changing it takes Admin access.",
      ),
    ).toBeDefined();
    tab("Profile");
    expect(disabled(field("Purpose"))).toBe(false);
    cleanup();

    edit(scopedState(fixtureCompany(), "engineering"), "unit:platform");
    tab("Leadership");
    expect(disabled(field("Reports to"))).toBe(false);
  });

  // AN AGENT'S INTEGRATIONS ARE AN ADMINISTRATOR'S. The lead's draft holds no
  // company settings, so the tab names what the agent is on at, says who
  // changes it, and claims nothing of what the company connected.
  test("the integrations an agent is on at are for reading, with who may change them", () => {
    const reason =
      /Turning an integration on for an agent, or raising what it may do there, takes Admin access, on the integration's Agents tab\./;
    const company = fixtureCompany();
    company.units![0]!.roles![1]!.integrations = {
      gitlab: { enabled: true, access_level: 30 },
      jira: { enabled: true },
      aws: { enabled: false },
    };
    edit(scopedState(company, "engineering"), "seat:dev");
    tab("Integrations");
    const on = screen.getByRole("list", { name: "Integrations this agent is on at" });
    expect([...on.children].map((li) => li.textContent)).toEqual(["Atlassian", "GitLab"]);
    expect(screen.getByText(reason)).toBeDefined();
    expect(screen.queryByText(/not in use/)).toBeNull();
    cleanup();

    delete company.units![0]!.roles![1]!.integrations;
    edit(scopedState(company, "engineering"), "seat:dev");
    tab("Integrations");
    expect(screen.getByText("This agent is on at no integration.")).toBeDefined();
    expect(screen.queryByText(/not in use/)).toBeNull();
    cleanup();

    edit(keyedState(company), "seat:dev");
    tab("Integrations");
    expect(screen.queryByText(reason)).toBeNull();
  });

  // UNDER ANOTHER HANDLE IT IS A NEW AGENT WITH THE INTEGRATION ON, so the
  // engine refuses a lead the replacement and the editor offers none.
  test("an agent with access at an integration is not replaced by its lead", () => {
    const company = fixtureCompany();
    company.units![0]!.roles![1]!.integrations = { gitlab: { enabled: true, access_level: 20 } };
    const button = () => screen.getByRole("button", { name: "Replace this seat…" });
    edit(scopedState(company, "engineering"), "seat:dev");
    expect(disabled(button())).toBe(true);
    expect(screen.getAllByText(/Under another handle this is a new agent/).length).toBeGreaterThan(
      0,
    );
    cleanup();
    edit(keyedState(company), "seat:dev");
    expect(disabled(button())).toBe(false);
    cleanup();
    edit(scopedState(fixtureCompany(), "engineering"), "seat:dev");
    expect(disabled(button())).toBe(false);
  });

  // THE KEYS ANOTHER SYSTEM FINDS A NODE BY are the company grant's on every
  // node of the draft, so they are drawn and never edited, with the reason.
  // Each is looked for on the tab that draws it.
  test("a key another system finds a seat or unit by is fixed, with the reason", () => {
    const reason =
      /Another system finds a seat or unit by this, so setting or changing it takes Admin access\./;
    const drawn = (where: Record<string, readonly string[]>, expected: boolean) => {
      for (const [label, fields] of Object.entries(where)) {
        tab(label);
        for (const name of fields) expect(disabled(field(name)), name).toBe(expected);
      }
    };
    edit(scopedState(fixtureCompany(), "engineering"), "unit:platform");
    drawn({ Leadership: ["Channel"], Work: ["Tracker project", "Knowledge space"] }, true);
    expect(screen.getAllByText(reason).length).toBeGreaterThan(0);
    drawn({ Profile: ["Purpose"] }, false);
    cleanup();

    edit(scopedState(fixtureCompany(), "engineering"), "seat:dev");
    drawn({ Profile: ["Email"], Work: ["Tracker project", "Knowledge space"] }, true);
    drawn({ Profile: ["Goal"] }, false);
    cleanup();

    edit(keyedState(fixtureCompany()), "seat:dev");
    drawn({ Profile: ["Email"], Work: ["Tracker project", "Knowledge space"] }, false);
    for (const label of screen.getAllByRole("tab").map((t) => t.textContent!)) {
      tab(label);
      expect(screen.queryByText(reason), label).toBeNull();
    }
  });
});

/*
 * THE PANEL'S OWN HEAD, which is what the console commits its edit panel from
 * and what this sheet did not have: a 49px band with a close control alone,
 * and the commit pair in a foot past 970px of scroll on a seat with a dozen
 * fields.
 */
describe("the head", () => {
  /** The panel's mark: the first drawing in it, which is the head's glyph. */
  const mark = (): string => document.querySelector("svg")!.outerHTML;

  test("Cancel and Apply are in the head, before every field, and there is no second way out", () => {
    edit(keyedState(fixtureCompany()), "seat:dev");
    const cancel = screen.getByRole("button", { name: "Cancel" });
    const apply = screen.getByRole("button", { name: "Apply" });
    const firstField = field("Name");
    for (const control of [cancel, apply]) {
      expect(
        control.compareDocumentPosition(firstField) & Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();
    }
    // Cancel IS the way out. A close control beside the title would be a
    // second, unnamed spelling of it, which is what the console does not have
    // and what this panel drew at the same time as Cancel.
    expect(screen.queryByRole("button", { name: "Close" })).toBeNull();
  });

  /*
   * THE NODE'S OWN MARK, not a pencil on all four. The head used to draw an
   * edit glyph for the company, a unit, an agent seat and a human seat alike,
   * so the panel said that it edits rather than what it is editing.
   */
  test("each kind of node is marked as its own kind", () => {
    const human = fixtureCompany();
    human.units![0]!.roles![1] = { name: "Dev", kind: "human", contact: { github_login: "dev" } };
    const cases: [CompanyDocument, NodeKey][] = [
      [fixtureCompany(), COMPANY_KEY],
      [fixtureCompany(), "unit:engineering"],
      [fixtureCompany(), "seat:dev"],
      [human, "seat:dev"],
    ];
    const drawn: string[] = [];
    for (const [doc, key] of cases) {
      edit(keyedState(doc), key);
      drawn.push(mark());
      cleanup();
    }
    expect(new Set(drawn).size).toBe(4);
  });
});

/*
 * HOW AN AGENT IS DRAWN IS ITS AUTHOR'S CHOICE, and only an agent's: its
 * editor offers a Crewlet character and a colour, both written to the seat's
 * own `avatar` block, and a person's editor and a unit's offer neither. A
 * colour is never offered on a node that is not an agent: a person is drawn
 * as themself and a unit is the chart's neutral surface.
 */
describe("an agent seat's profile icon", () => {
  test("only an agent seat's editor offers a character and a colour", () => {
    const human = fixtureCompany();
    human.units![0]!.roles![1] = { name: "Dev", kind: "human", contact: { github_login: "dev" } };
    for (const [doc, key] of [
      [human, "seat:dev"],
      [fixtureCompany(), "unit:engineering"],
    ] as const) {
      edit(keyedState(doc), key);
      expect(screen.queryByRole("button", { name: /profile icon/ }), key).toBeNull();
      expect(screen.queryByRole("radiogroup", { name: "Character" }), key).toBeNull();
      expect(screen.queryByRole("radiogroup", { name: "Color" }), key).toBeNull();
      cleanup();
    }
    edit(keyedState(fixtureCompany()), "seat:dev");
    openIcon();
    expect(screen.getAllByRole("radio", { name: /let$/ })).toHaveLength(AVATAR_CHARACTERS.length);
    const colors = within(screen.getByRole("radiogroup", { name: "Color" })).getAllByRole("radio");
    expect(colors.map((c) => c.textContent)).toEqual([
      "Purple",
      "Cyan",
      "Green",
      "Amber",
      "Rose",
      "Blue",
    ]);
  });

  test("a seat that chose nothing shows the original Crewlet in purple, and writes nothing untouched", () => {
    const view = edit(keyedState(fixtureCompany()), "seat:dev");
    expect(
      screen.getAllByRole("button", { name: "Change Dev's profile icon, now Crewlet in Purple" }),
    ).not.toHaveLength(0);
    openIcon();
    expect(screen.getByRole("radio", { name: "Crewlet", checked: true })).toBeDefined();
    expect(
      within(screen.getByRole("radiogroup", { name: "Color" })).getByRole("radio", {
        checked: true,
      }).textContent,
    ).toBe("Purple");
    fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
    type("Goal", "Ship");
    apply();
    expect(seatData(view.state(), "seat:dev").avatar).toBeUndefined();
  });

  test("the chosen character and colour are written to the seat's avatar, part by part", () => {
    const view = edit(keyedState(fixtureCompany()), "seat:dev");
    openIcon();
    fireEvent.click(screen.getByRole("radio", { name: "Hexlet" }));
    fireEvent.click(
      within(screen.getByRole("radiogroup", { name: "Color" })).getByRole("radio", {
        name: "Cyan",
      }),
    );
    apply();
    expect(seatData(view.state(), "seat:dev").avatar).toEqual({
      character: "hexlet",
      color: "cyan",
    });
  });
});

/*
 * THE TABS SAY WHERE TO LOOK. Each part of the node is a tab, and a tab whose
 * panel holds a problem, a warning or an unapplied change carries one marker,
 * the most urgent: a reader sees from the band which tab needs them, without
 * opening every one.
 */
describe("the tabs", () => {
  const tabNamed = (label: string) =>
    screen.getByRole("tab", { name: new RegExp(`^${label}`) }).textContent ?? "";

  test("an agent seat's parts are tabs, and the head names the seat by handle and kind only", () => {
    edit(keyedState(fixtureCompany()), "seat:vp-engineering");
    expect(screen.getAllByRole("tab").map((t) => t.textContent)).toEqual([
      "Profile",
      "Work",
      "Model",
      "Integrations",
      "Advanced",
    ]);
    const dialog = screen.getByRole("dialog", { name: "Edit VP Engineering" });
    const description = document.getElementById(dialog.getAttribute("aria-describedby")!)!;
    expect(description.textContent).toBe("@vp-engineering · Agent");
    expect(dialog.textContent).not.toMatch(/Reports to/);
  });

  test("a problem marks the tab that holds its field, and a change marks its own tab", () => {
    const state = checkWithProblems(keyedState(fixtureCompany()), [
      problemAt(
        ["units", 0, "roles", 1, "token_budget", "week"],
        "units[0].roles[1].token_budget.week: must be at least 1 token",
      ),
    ]);
    edit(state, "seat:dev");
    expect(tabNamed("Model")).toContain("1 problem");
    expect(tabNamed("Work")).toBe("Work");
    expect(tabNamed("Profile")).toBe("Profile");
    type("Goal", "Ship");
    expect(tabNamed("Profile")).toContain("Changed");
    // A problem outranks a change on the same tab: one marker, the urgent one.
    tab("Model");
    type("Daily", "5000");
    expect(tabNamed("Model")).toContain("1 problem");
    expect(tabNamed("Model")).not.toContain("Changed");
  });

  // Apply cannot be pressed while the form refuses it, so the band says which
  // tab holds the reason, and submitting from any field (Enter) opens it.
  test("a field that blocks Apply marks its tab, and submitting opens it", () => {
    edit(keyedState(fixtureCompany()), "seat:dev");
    tab("Model");
    type("Weekly", "lots");
    tab("Profile");
    expect(tabNamed("Model")).toContain("1 problem");
    fireEvent.submit(field("Name").closest("form")!);
    expect(screen.getByRole("tab", { name: /^Model/ }).getAttribute("aria-selected")).toBe("true");
    expect(field("Weekly")).toBeDefined();
  });
});

describe("the unsaved-changes prompt", () => {
  const changes: [string, () => void][] = [
    ["a text field", () => type("Goal", "Ship")],
    [
      "a list",
      () => {
        type("New responsibility", "Review pull requests");
        fireEvent.keyDown(field("New responsibility"), { key: "Enter" });
      },
    ],
    [
      "the manages picker",
      () => {
        tab("Work");
        fireEvent.click(screen.getByRole("combobox", { name: /^Manages/ }));
        fireEvent.mouseDown(screen.getByRole("option", { name: /SRE/ }));
      },
    ],
    [
      "a choice",
      () => {
        tab("Advanced");
        choose("Starts another run", "When the agent decides to");
      },
    ],
    [
      "a model chain",
      () => {
        tab("Model");
        fireEvent.click(screen.getByRole("combobox", { name: /^Providers/ }));
        fireEvent.mouseDown(screen.getByRole("option", { name: /smart/ }));
      },
    ],
  ];

  test.each(changes)("asks before discarding a change to %s", (_, change) => {
    const view = edit(keyedState(connected()), "seat:dev");
    change();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    const prompt = screen.getByRole("alertdialog", { name: "Discard your changes?" });
    expect(view.onClose).not.toHaveBeenCalled();
    fireEvent.click(within(prompt).getByRole("button", { name: "Discard changes" }));
    expect(view.onClose).toHaveBeenCalledTimes(1);
    expect(view.state().log.ops).toHaveLength(0);
  });

  // A MOVE TO ANOTHER ENTRY takes the form with it, whatever makes it: one of
  // the form's own links, Back or Forward, or a push from code. So a changed
  // form holds every move and asks first; keeping the changes undoes the
  // move, and discarding them makes it.
  test("a link, Back and a push each ask before they leave a changed form", async () => {
    history.replaceState(null, "", "#/company/org");
    const view = edit(keyedState(fixtureCompany()), "seat:dev");
    // The line naming the tools the company does not use links to where they are connected.
    const link = () => {
      tab("Integrations");
      return within(screen.getByText(/not in use\./).closest("p")!).getByRole("link");
    };
    const prompt = () => screen.findByRole("alertdialog", { name: "Discard your changes?" });
    // Untouched: the link simply goes.
    fireEvent.click(link());
    await waitFor(() => expect(location.hash).toBe("#/company/integrations"));
    expect(screen.queryByRole("alertdialog", { name: "Discard your changes?" })).toBeNull();
    act(() => {
      location.hash = "#/company/org";
    });
    await waitFor(() => expect(location.hash).toBe("#/company/org"));

    tab("Profile");
    type("Goal", "Ship");
    fireEvent.click(link());
    const asked = await prompt();
    expect(asked.textContent).toContain("Your edits to Dev aren’t in the draft yet.");
    // Held, and undone: the page is where it was, and so is the form.
    await waitFor(() => expect(location.hash).toBe("#/company/org"));
    fireEvent.click(within(asked).getByRole("button", { name: "Keep editing" }));
    tab("Profile");
    expect((field("Goal") as HTMLTextAreaElement).value).toBe("Ship");

    act(() => history.back());
    fireEvent.click(within(await prompt()).getByRole("button", { name: "Keep editing" }));
    await waitFor(() => expect(location.hash).toBe("#/company/org"));
    expect(view.onClose).not.toHaveBeenCalled();

    act(() => history.back());
    fireEvent.click(within(await prompt()).getByRole("button", { name: "Discard changes" }));
    expect(view.onClose).toHaveBeenCalledTimes(1);
    // The move the reader asked for is made: back past the entry they were on.
    await waitFor(() => expect(location.hash).toBe("#/company/integrations"));
    cleanup();
    history.replaceState(null, "", "#/");
  });

  /*
   * AND A MOVE THAT IS NOT A DEPARTURE IS NOT ASKED ABOUT. Choosing Structure's
   * Table tab, or the reporting chart, is a move the guard is asked about (a
   * followed link, or a `section` the router PUSHES for), and it keeps the
   * builder, the draft and this form exactly as they are. A guard that asked here would be a
   * departure prompt over a reader who chose a view, which is the shape a
   * predicate naming the wrong screen produces for EVERY move.
   */
  test("a move within the builder is not a departure, and asks nothing", async () => {
    history.replaceState(null, "", "#/company/org");
    const view = edit(keyedState(fixtureCompany()), "seat:dev");
    type("Goal", "Ship");
    for (const hash of [
      "#/company/org/table",
      "#/company/org?chart=reporting",
      "#/company/org?chart=reporting&seat=ceo",
    ]) {
      act(() => {
        location.hash = hash;
      });
      await waitFor(() => expect(location.hash).toBe(hash));
      expect(screen.queryByRole("alertdialog", { name: "Discard your changes?" }), hash).toBeNull();
    }
    // The form is still open, still changed, and was never closed.
    expect((field("Goal") as HTMLTextAreaElement).value).toBe("Ship");
    expect(view.onClose).not.toHaveBeenCalled();
    cleanup();
    history.replaceState(null, "", "#/");
  });

  test("a schedule toggle is a change too", () => {
    const view = edit(keyedState(fixtureCompany()), "unit:engineering");
    tab("Work");
    fireEvent.click(screen.getByRole("checkbox", { name: "Enabled: standup" }));
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("alertdialog", { name: "Discard your changes?" })).toBeDefined();
    expect(view.onClose).not.toHaveBeenCalled();
  });

  test("Keep editing and one Escape close only the question, and the edit is still there", () => {
    const view = edit(keyedState(fixtureCompany()), "seat:dev");
    type("Goal", "Ship");
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Keep editing" }));
    expect(screen.queryByRole("alertdialog", { name: "Discard your changes?" })).toBeNull();
    expect((field("Goal") as HTMLTextAreaElement).value).toBe("Ship");

    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
    expect(screen.queryByRole("alertdialog", { name: "Discard your changes?" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Edit Dev" })).toBeDefined();
    expect(view.onClose).not.toHaveBeenCalled();
  });
});

describe("seat fields", () => {
  test("an existing seat's handle is read-only with the reason; a new seat's is editable", () => {
    edit(keyedState(fixtureCompany()), "seat:dev");
    expect(screen.queryByLabelText(labelled("Handle"))).toBeNull();
    expect(screen.getByText(/A seat’s handle can’t change/)).toBeDefined();
    cleanup();
    const state = builderReducer(keyedState(fixtureCompany()), {
      type: "record",
      intent: {
        type: "addSeat",
        key: "new:qa",
        placement: { parent: "unit:sales", after: null },
        data: { name: "QA", handle: "qa" },
      },
    });
    edit(state, "new:qa");
    expect((field("Handle") as HTMLInputElement).value).toBe("qa");
  });

  // A SEAT WITH ANOTHER HANDLE IS ANOTHER SEAT, so the editor never retypes a
  // saved seat's handle: it replaces the seat, in one recorded step, after
  // saying what a new seat means.
  test("a saved seat is replaced under a new handle, after saying what that means", () => {
    const view = edit(keyedState(fixtureCompany()), "seat:dev");
    fireEvent.click(screen.getByRole("button", { name: "Replace this seat…" }));
    expect(
      screen.getByText(/This is a new seat: a new mailbox, new memory and a new agent id/),
    ).toBeDefined();
    expect((field("New handle") as HTMLInputElement).value).toBe("dev-2");
    expect(screen.queryByText(/These credentials do not carry over/)).toBeNull();
    const replace = () => screen.getByRole("button", { name: "Replace seat" }) as HTMLButtonElement;
    type("New handle", "ceo");
    expect(screen.getByText("ceo already names a seat or a unit.")).toBeDefined();
    expect(replace().disabled).toBe(true);
    type("New handle", "developer");
    fireEvent.click(replace());
    expect(view.onClose).toHaveBeenCalledTimes(1);
    expect(view.state().log.ops).toEqual([
      expect.objectContaining({ type: "replaceSeat", target: "seat:dev", handle: "developer" }),
    ]);
    expect(locate(view.state().draft, "seat:dev")).toBeUndefined();
  });

  test("replacing a seat names each credential it holds as a masked value, which does not carry over", () => {
    const company = fixtureCompany();
    company.units![0]!.roles![1]!.mcp_env = {
      git: { TOKEN: "__redacted__", HOST: "${GIT_HOST}" },
    };
    edit(keyedState(company), "seat:dev");
    fireEvent.click(screen.getByRole("button", { name: "Replace this seat…" }));
    expect(
      screen.getByText(/These credentials do not carry over: mcp_env\.git\.TOKEN\./),
    ).toBeDefined();
  });

  test("a seat with changes in its form is not replaced until they are applied or discarded", () => {
    edit(keyedState(fixtureCompany()), "seat:dev");
    type("Goal", "Ship");
    const button = screen.getByRole("button", { name: "Replace this seat…" }) as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    expect(
      screen.getByText(/Apply or discard the changes in this form before replacing it/),
    ).toBeDefined();
  });

  // A NEW SEAT'S HANDLE IS ITS OWN from the add, and may be retyped before the save.
  test("a new seat's handle is checked as it is typed", () => {
    const added = builderReducer(keyedState(fixtureCompany()), {
      type: "record",
      intent: {
        type: "addSeat",
        key: "new:qa",
        placement: { parent: "unit:sales", after: null },
        data: { name: "QA", handle: "qa" },
      },
    });
    const view = edit(added, "new:qa");
    type("Handle", "dev");
    expect(shownReason("dev already names a seat or a unit.")).toBeDefined();
    expect(applyRefuses()).toBe(true);
    type("Handle", "Quality");
    expect(applyRefuses()).toBe(true);
    type("Handle", "quality");
    apply();
    expect(seatData(view.state(), "new:qa").handle).toBe("quality");
  });

  // THE ORDER IS THE CHAIN, read first to last, so it is MOVED rather than
  // retyped. The help line used to end "to change the order, remove a provider
  // and choose it again", which was a workaround for a control that could not
  // reorder its own chips.
  test("a model chain says the order it is tried in, and is reordered in place", () => {
    const doc = connected();
    doc.units![0]!.roles![1]!.llm = ["smart", "fast"];
    const view = edit(keyedState(doc), "seat:dev");
    tab("Model");
    expect(screen.getByText("Tried in this order: smart, then fast.")).toBeDefined();

    fireEvent.click(screen.getByRole("button", { name: "Move fast earlier" }));
    expect(screen.getByText("Tried in this order: fast, then smart.")).toBeDefined();

    apply();
    expect(view.state().log.ops).toHaveLength(1);
    expect(seatData(view.state(), "seat:dev").llm).toEqual(["fast", "smart"]);
  });

  test("a GitLab block without provisioning says GitLab is not set up", () => {
    const doc = fixtureCompany();
    doc.integrations = { ...doc.integrations, gitlab: { enabled: true } };
    edit(keyedState(doc), "seat:dev");
    tab("Integrations");
    expect(screen.getByText(/GitLab isn’t set up\./)).toBeDefined();
  });

  test("a seat, a unit and the company each need a name before Apply", () => {
    const cases: [NodeKey, string, string][] = [
      ["seat:dev", "Name", "A seat needs a name."],
      ["unit:engineering", "Name", "A unit needs a name."],
      [COMPANY_KEY, "Company name", "The company needs a name."],
    ];
    for (const [key, label, reason] of cases) {
      edit(keyedState(fixtureCompany()), key);
      type(label, "  ");
      expect(shownReason(reason)).toBeDefined();
      expect(applyRefuses()).toBe(true);
      cleanup();
    }
  });

  test("a node that has left the draft opens as an editor that says so", () => {
    edit(keyedState(fixtureCompany()), "seat:gone");
    expect(screen.getByText("This node is no longer in the draft")).toBeDefined();
    expect(screen.queryByRole("button", { name: "Apply" })).toBeNull();
  });

  // A manages entry that names both a seat and a unit names the seat, so a
  // unit sharing a seat's name, or the edited seat's own, is not offered as a
  // second meaning of it.
  test("a unit that shares a seat's name is not offered as a second meaning of it", () => {
    const doc = fixtureCompany();
    doc.roles!.push({ name: "Sales" });
    edit(keyedState(doc), "seat:dev");
    tab("Work");
    fireEvent.click(screen.getByRole("combobox", { name: /^Manages/ }));
    expect(screen.getAllByRole("option", { name: /^Sales/ })).toHaveLength(1);
    expect(screen.getByRole("option", { name: /^Engineering/ })).toBeDefined();
    cleanup();

    edit(keyedState(doc), "seat:sales");
    tab("Work");
    fireEvent.click(screen.getByRole("combobox", { name: /^Manages/ }));
    expect(screen.queryByRole("option", { name: /^Sales/ })).toBeNull();
  });

  test("automatic reports are their own read-only group beside the manages list", () => {
    edit(
      keyedState(fixtureCompany(), {
        seats: { "units[0].roles[0]": { auto_reports: ["dev"], reports: ["dev"] } },
      }),
      "seat:vp-engineering",
    );
    tab("Work");
    const row = screen.getByText("Lead of Engineering").closest(".crewlet-fact-list__row")!;
    expect(row.textContent).toContain("Dev");
    expect(screen.getByRole("combobox", { name: /^Manages/ })).toBeDefined();
  });

  test("the model is a chain over the company's providers; a per-phase mapping is shown and not edited", () => {
    edit(keyedState(connected()), "seat:dev");
    tab("Model");
    expect(screen.getByText("Empty runs on smart, the default.")).toBeDefined();
    cleanup();
    const doc = connected();
    doc.units![0]!.roles![1]!.llm = { default: "fast", review: ["smart", "fast"] };
    edit(keyedState(doc), "seat:dev");
    tab("Model");
    expect(screen.queryByRole("combobox", { name: /^Providers/ })).toBeNull();
    expect(screen.getByText("review: smart, then fast")).toBeDefined();
    expect(
      screen.getByRole("link", { name: "Edit in the configuration document" }).getAttribute("href"),
    ).toBe("#/settings/config");
  });

  // Read only, the banner is the reason Apply is unavailable; a caption asking
  // to correct a field nobody can type in would be a second, wrong one.
  test("a read-only editor asks nobody to correct a field", () => {
    const doc = fixtureCompany();
    doc.units![0]!.roles![1]!.token_budget = { week: -5 };
    edit(keyedState(doc), "seat:dev", { readOnly: true });
    expect(screen.getByText("Read-only right now.")).toBeDefined();
    // The foot says the posture, not the field: a form nobody can write is
    // not a form with a mistake in it.
    expect(shownReason("Read-only.")).toBeDefined();
    cleanup();
    edit(keyedState(doc), "seat:dev");
    expect(shownReason("Correct the token budget first.")).toBeDefined();
  });

  test("a malformed token ceiling blocks Apply with the reason, under its own window", () => {
    edit(keyedState(fixtureCompany()), "seat:dev");
    tab("Model");
    type("Weekly", "lots");
    expect(applyRefuses()).toBe(true);
    expect(
      screen.getByText(
        "Give a whole number of tokens (40000000, or 40M), or leave it empty for no weekly ceiling.",
      ),
    ).toBeDefined();
  });

  // A 0 WAS "UNLIMITED" AND IS REFUSED NOW, by the engine and so by the form
  // before a save: the only way to leave a window uncapped is an empty box.
  test("a ceiling of 0 is refused in the engine's words", () => {
    edit(keyedState(fixtureCompany()), "seat:dev");
    tab("Model");
    type("Daily", "0");
    expect(applyRefuses()).toBe(true);
    expect(
      screen.getByText("A ceiling of 0 is refused: leave it empty for no daily ceiling."),
    ).toBeDefined();
  });

  // ONE BOX PER WINDOW, and a saved window is shown in its own box: the
  // form reads the mapping the engine writes, not one number.
  test("each window the seat caps is shown in its own box", () => {
    const doc = fixtureCompany();
    doc.units![0]!.roles![1]!.token_budget = { day: 1500, month: 40000 };
    edit(keyedState(doc), "seat:dev");
    tab("Model");
    const box = (label: string) => field(label) as HTMLInputElement;
    expect(box("Daily").value).toBe("1.5k");
    expect(box("Weekly").value).toBe("");
    expect(box("Monthly").value).toBe("40k");
  });

  // A CEILING READS AS EVERY BUDGET SCREEN DRAWS IT, where 400000000 left a reader
  // counting zeros to tell it from 4B, and what is typed says what it reads as.
  // Opening and applying writes nothing new: the spelling reads back exactly.
  // Mutation: fill the box with the digits, or say nothing about what was typed.
  test("a ceiling reads in the budget screens' spelling, and says what a typed one reads as", () => {
    const doc = fixtureCompany();
    doc.units![0]!.roles![1]!.token_budget = { day: 400_000_000 };
    edit(keyedState(doc), "seat:dev");
    tab("Model");
    const daily = field("Daily") as HTMLInputElement;
    expect(daily.value).toBe("400M");
    expect(screen.getByText(/^= 400M tokens per day\./)).toBeDefined();
    type("Daily", "4000000000");
    expect(screen.getByText(/^= 4B tokens per day\./)).toBeDefined();
    expect(screen.getByText(/^Tokens per week, like 40M\./)).toBeDefined();
  });

  // THE THREE WINDOWS ARE WRITTEN AS THE ENGINE READS THEM: one key per
  // calendar window on the seat's `token_budget`, each a number of tokens —
  // never a single lifetime ceiling, which the periodic budgets replaced.
  test("the budget editor writes the day, week and month the reader typed", () => {
    const view = edit(keyedState(fixtureCompany()), "seat:dev");
    tab("Model");
    type("Daily", "2000");
    type("Weekly", "10000");
    type("Monthly", "40000");
    apply();
    expect(view.state().log.ops).toHaveLength(1);
    expect(seatData(view.state(), "seat:dev").token_budget).toEqual({
      day: 2000,
      week: 10000,
      month: 40000,
    });
  });

  // A SEAT KEEPS ITS KIND. The two kinds share almost no fields, so the editor
  // states the kind as a locked fact and offers Delete instead of a switch.
  test("a seat's kind is a fact it keeps, and the editor deletes the seat instead", () => {
    const view = edit(keyedState(fixtureCompany()), "seat:dev");
    expect(screen.queryByRole("button", { name: /^Change to/ })).toBeNull();
    const kind = screen.getByText("Kind").closest(".crewlet-fact-list__row")!;
    expect(kind.textContent).toContain("Agent");
    expect(kind.textContent).toContain("To change it, delete the seat and add a new one.");
    fireEvent.click(screen.getByRole("tab", { name: "Advanced" }));
    fireEvent.click(screen.getByRole("button", { name: "Delete seat" }));
    expect(view.onClose).toHaveBeenCalledTimes(1);
    expect(view.spies.openDelete).toHaveBeenCalledWith("seat:dev");
  });

  // THE ADVANCED FACTS ARE FIELDS NOW: the per-phase models on Model, and
  // placement and the executor box's own settings on
  // Advanced. What the builder still does not edit (the box's setup and
  // environment, the tool credentials, a setting that names it) is shown with
  // where it is edited instead.
  test("the advanced settings are fields, and what stays the document's says where it is edited", () => {
    const doc = fixtureCompany();
    Object.assign(doc.units![0]!.roles![1]!, {
      llm_review: ["smart", "fast"],
      llm_intake: "smart",
      sandbox: { env: { KEY: "__redacted__" }, max_turns: 40 },
      placement: { labels: { region: "eu" } },
    });
    edit(keyedState(doc), "seat:dev");
    tab("Model");
    const reviewer = screen.getByRole("list", { name: "Chosen: Reviewer model providers" });
    expect(reviewer.textContent).toContain("smart");
    expect(reviewer.textContent).toContain("fast");
    expect(
      screen.getByRole("list", { name: "Chosen: Intake model providers" }).textContent,
    ).toContain("smart");
    tab("Advanced");
    expect(screen.getByRole("list", { name: "Chosen: Node labels" }).textContent).toContain(
      "region=eu",
    );
    expect((field("Rounds per run") as HTMLInputElement).value).toBe("40");
    const section = screen
      .getByRole("heading", { name: "From the configuration document" })
      .closest("section") as HTMLElement;
    const fact = (label: string) =>
      within(section).getByText(label).closest(".crewlet-fact-list__row") as HTMLElement;
    expect(fact("Executor box setup").textContent).toContain("1 variable · up to 40 turns");
    expect(fact("Executor box setup").textContent).toContain("edited in the configuration file");
    // One that names another seat is not this one's to show.
    expect(within(section).queryByText(/Who gets a ticket/)).toBeNull();
    expect(section.innerHTML).not.toContain("__redacted__");
  });

  // WHAT THE BUILDER EDITS IS NEVER THE DOCUMENT'S TOO: a box holding only the
  // settings on this tab has no row sending the reader to the file for them.
  test("a seat whose box holds only what the builder edits has no setup row", () => {
    const doc = fixtureCompany();
    Object.assign(doc.units![0]!.roles![1]!, {
      sandbox: {
        pause_ttl_seconds: 0,
        max_turns: 40,
        hold_check_seconds: 3600,
        max_concurrent_runs: 2,
        concurrency: "auto",
      },
    });
    edit(keyedState(doc), "seat:dev");
    tab("Advanced");
    expect(field("Starts another run").textContent).toContain("When the agent decides to");
    expect(screen.queryByText("Executor box setup")).toBeNull();
  });

  // THE BROWSER STAYS THE DOCUMENT'S: the builder does not edit it, so a block
  // asking for nothing but a browser still has its row.
  test("a seat whose box asks only for a browser shows it, and where it is edited", () => {
    const doc = fixtureCompany();
    Object.assign(doc.units![0]!.roles![1]!, { sandbox: { browser: true } });
    edit(keyedState(doc), "seat:dev");
    tab("Advanced");
    const section = screen
      .getByRole("heading", { name: "From the configuration document" })
      .closest("section") as HTMLElement;
    const box = within(section)
      .getByText("Executor box setup")
      .closest(".crewlet-fact-list__row") as HTMLElement;
    expect(box.textContent).toContain("A browser");
    expect(box.textContent).toContain(
      "Its setup, environment, tool servers and browser are edited in the configuration file.",
    );
  });

  test("the advanced fields apply as one edit, each key the seat's own", () => {
    const doc = fixtureCompany();
    Object.assign(doc.units![0]!.roles![1]!, {
      sandbox: { env: { KEY: "v" }, max_turns: 40 },
      placement: { labels: { region: "eu" } },
    });
    const view = edit(keyedState(doc), "seat:dev");
    tab("Advanced");
    type("Pinned to node", "node-a");
    type("Rounds per run", "25");
    type("Paused for, in seconds", "0");
    type("Runs at once", "2");
    choose("Starts another run", "When the agent decides to");
    apply();
    expect(view.state().log.ops).toHaveLength(1);
    const data = seatData(view.state(), "seat:dev");
    expect(data.placement).toEqual({ node: "node-a", labels: { region: "eu" } });
    // THE BOX KEEPS WHAT IT DOES NOT EDIT, and 0 is a setting, never "unset".
    expect(data.sandbox).toEqual({
      env: { KEY: "v" },
      max_turns: 25,
      pause_ttl_seconds: 0,
      max_concurrent_runs: 2,
      concurrency: "auto",
    });
  });

  test("a number the executor box cannot take holds Apply, with why", () => {
    edit(keyedState(fixtureCompany()), "seat:dev");
    tab("Advanced");
    type("Rounds per run", "lots");
    expect(applyRefuses()).toBe(true);
    expect(errorOf(field("Rounds per run"))?.textContent).toContain("Write a whole number");
  });

  // WHAT AN EMPTY RUN CAP MEANS FOLLOWS THE CHOICE BESIDE IT: two for a seat that starts
  // another whenever there is room, no number for an agent that decides.
  test("an empty run cap says what it means for who starts the seat's next run", () => {
    edit(keyedState(fixtureCompany()), "seat:dev");
    tab("Advanced");
    expect(screen.getByText(/never two in one conversation\. Empty is 2\.$/)).toBeDefined();
    choose("Starts another run", "When the agent decides to");
    expect(
      screen.getByText(/never two in one conversation\. Empty is no fixed number/),
    ).toBeDefined();
    expect(screen.queryByText(/Empty is 2\./)).toBeNull();
  });

  // A run cap counts runs: 0 would be a seat that never works, refused here as
  // the engine refuses it, where 0 rounds or seconds is a setting.
  test("a run cap below one holds Apply, with why", () => {
    edit(keyedState(fixtureCompany()), "seat:dev");
    tab("Advanced");
    type("Runs at once", "0");
    expect(applyRefuses()).toBe(true);
    expect(errorOf(field("Runs at once"))?.textContent).toContain("at least 1");
  });

  test("a human seat shows contact and availability, and no agent-only field", () => {
    const doc = fixtureCompany();
    // Hosting its own code, so an agent seat here would be offered a code access.
    doc.code = { backend: "gitlet" };
    doc.units![0]!.roles![1] = { name: "Dev", kind: "human", contact: { github_login: "dev" } };
    edit(keyedState(doc), "seat:dev");
    expect(screen.getAllByRole("tab").map((t) => t.textContent)).toEqual([
      "Profile",
      "Contact",
      "Work",
    ]);
    expect(screen.queryByLabelText(labelled("Behavioral guidelines"))).toBeNull();
    tab("Contact");
    expect((field("GitHub login") as HTMLInputElement).value).toBe("dev");
    expect(field("Availability")).toBeDefined();
    // A tier caps nothing a person does — they act on every code host as
    // themselves — so no tab offers one, even where the company hosts code.
    for (const label of screen.getAllByRole("tab").map((t) => t.textContent!)) {
      tab(label);
      expect(screen.queryByLabelText(labelled("Code access")), label).toBeNull();
    }
  });

  // AN APP THAT ASKS PEOPLE FOR THEIR ACCOUNT asks here in its own words, with what the
  // engine said of one under its box; and an account at a connection that is gone stays
  // until somebody takes it away.
  test("a person's accounts at connected apps are asked for, and a stale one is there to clear", async () => {
    stubEngine((call) =>
      call.path === "/modules"
        ? engineAnswer({ modules: [PEOPLED_DESK] }, 200)
        : engineAnswer({}, 404),
    );
    const doc = withDesks(fixtureCompany());
    const contact = { github_login: "dev", accounts: { desk: "jane", old: "o-1" } };
    doc.units![0]!.roles![1] = { name: "Dev", kind: "human", contact };
    const said = "no member is called that";
    const state = checkWithProblems(keyedState(doc), [
      problemAt(["units", 0, "roles", 1, "contact", "accounts", "desk"], said),
    ]);
    const view = edit(state, "seat:dev", {
      viewer: ADMIN_VIEWER as unknown as NonNullable<HarnessOptions["viewer"]>,
    });
    tab("Contact");
    expect((field("Account at old") as HTMLInputElement).value).toBe("o-1");
    const desk = (await screen.findByLabelText(labelled("Desk member ID"))) as HTMLInputElement;
    expect(desk.value).toBe("jane");
    expect(errorOf(desk)?.textContent).toContain(said);
    type("Desk member ID", "d-1");
    type("Desk member ID (desk_eu)", "d-2");
    type("Account at old", "");
    expect(field("Account at old")).toBeDefined();
    apply();
    expect(seatData(view.state(), "seat:dev").contact).toEqual({
      github_login: "dev",
      accounts: { desk: "d-1", desk_eu: "d-2" },
    });
  });
});

/*
 * WHO HOLDS A PERSON'S SEAT is said where the seat is edited — the one
 * [SeatHolding] the seat's page and the chart draw — for every signed-in
 * reader, since who holds a seat is part of the overview, with the gestures
 * that fill or free it for an admin alone. A browser nobody signed in on is
 * asked nothing. A seat this draft added holds nobody until a save declares it.
 */
describe("who holds a person's seat", () => {
  const humanDev = () => {
    const doc = fixtureCompany();
    doc.units![0]!.roles![1] = { name: "Dev", handle: "dev", kind: "human" };
    return doc;
  };
  const reader = (grants: string[], login = "ada.admin") => ({
    login,
    grants,
    handle: "ceo",
    owner: "ceo",
    name: "Ada",
    kind: "human",
    acts: [],
    project: "",
    config_writer: true,
    config_managed_by: [],
    chat_vendor: null,
  });
  const seats = vi.fn((input: RequestInfo | URL) =>
    Promise.resolve(
      new URL(String(input), "http://engine.test").pathname === "/iam/seats"
        ? new Response(JSON.stringify({ seats: [{ handle: "dev", name: "Dev" }] }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          })
        : new Response(JSON.stringify({ error: "no_route" }), { status: 404 }),
    ),
  );
  afterEach(() => {
    seats.mockClear();
    vi.unstubAllGlobals();
  });

  test("a vacant seat says so, and offers Invite and Create to whoever manages people", async () => {
    vi.stubGlobal("fetch", seats);
    edit(keyedState(humanDev()), "seat:dev", {
      viewer: reader(["admin"]),
    });
    const person = await screen.findByRole("region", { name: "Person" });
    expect(await within(person).findByText("This seat is open.")).toBeDefined();
    expect(within(person).getByRole("button", { name: "Invite" })).toBeDefined();
    expect(within(person).getByRole("button", { name: "Add person" })).toBeDefined();
  });

  test("a reader without Admin reads the holding and is offered no gesture", async () => {
    vi.stubGlobal("fetch", seats);
    edit(keyedState(humanDev()), "seat:dev", { viewer: reader(["worklet", "doclet"]) });
    const person = await screen.findByRole("region", { name: "Person" });
    expect(await within(person).findByText("This seat is open.")).toBeDefined();
    expect(within(person).queryByRole("button")).toBeNull();
  });

  test("a browser nobody signed in on is shown nothing, and nothing is asked", async () => {
    vi.stubGlobal("fetch", seats);
    edit(keyedState(humanDev()), "seat:dev", { viewer: reader([], "") });
    await afterMicrotasks();
    expect(screen.queryByRole("region", { name: "Person" })).toBeNull();
    expect(seats).not.toHaveBeenCalled();
  });

  test("a seat this draft added holds nobody until it is saved, and the directory is not asked", async () => {
    vi.stubGlobal("fetch", seats);
    const added = builderReducer(keyedState(fixtureCompany()), {
      type: "record",
      intent: {
        type: "addSeat",
        key: "new:pat",
        placement: { parent: "unit:sales", after: null },
        data: { name: "Pat", handle: "pat", kind: "human" },
      },
    });
    edit(added, "new:pat", { viewer: reader(["admin"]) });
    const person = await screen.findByRole("region", { name: "Person" });
    expect(person.textContent).toContain("Save the org first.");
    expect(within(person).queryByRole("button")).toBeNull();
    expect(seats).not.toHaveBeenCalled();
  });
});

describe("integrations", () => {
  test("a tool the company has not connected says so and links to Integrations", () => {
    edit(keyedState(fixtureCompany()), "seat:dev");
    tab("Integrations");
    // ONE LINE for every tool the company does not use, never a section each.
    const unused = screen.getByText("GitHub and Slack: not in use.").closest("p")!;
    expect(within(unused).getByRole("link").getAttribute("href")).toBe("#/company/integrations");
    expect(screen.queryByRole("region", { name: "GitHub" })).toBeNull();
    // Nothing reads a seat's code access here: the company runs no Gitlet.
    expect(screen.queryByLabelText(labelled("Code access"))).toBeNull();
    // WHAT A SEAT OWNS IS NO TOOL'S. The tracker project and the knowledge
    // space are the document's own fields, whichever backend runs either, so
    // they are drawn with no vendor connected, and neither says Jira or
    // Confluence is missing.
    expect(screen.queryByText("Jira is not connected.", { exact: false })).toBeNull();
    expect(screen.queryByText("Confluence is not connected.", { exact: false })).toBeNull();
    tab("Work");
    expect(field("Tracker project")).toBeDefined();
    expect(field("Knowledge space")).toBeDefined();
  });

  // SHOWN, NEVER EDITED: GitLab's Agents tab sets it, so a second control here
  // would be a second place to grant it from.
  test("an agent's GitLab access is its own, with the way to where it is set", () => {
    const shown = (gitlab?: Record<string, unknown>) => {
      const doc = fixtureCompany();
      if (gitlab) doc.units![0]!.roles![1]!.integrations = { gitlab };
      edit(keyedState(doc), "seat:dev");
      tab("Integrations");
      const card = screen.getByRole("region", { name: "GitLab" });
      expect(within(card).queryByRole("combobox")).toBeNull();
      expect(within(card).getByRole("link").getAttribute("href")).toBe("#/company/integrations");
      const text = card.textContent;
      cleanup();
      return text;
    };
    expect(shown()).toContain("No access");
    expect(shown({ enabled: true, access_level: 40 })).toContain("Maintainer");
  });

  // A PERSON OWNS NO PROJECT OR SPACE: the engine refuses a human seat either
  // field, so its editor offers neither.
  test("a human seat's editor offers no tracker project or knowledge space", () => {
    const doc = fixtureCompany();
    doc.units![0]!.roles![1] = {
      name: "Dev",
      handle: "dev",
      kind: "human",
      contact: { github_login: "dev" },
    };
    edit(keyedState(doc), "seat:dev");
    // Every tab draws its own panel, so every one of them is looked in.
    for (const label of screen.getAllByRole("tab").map((t) => t.textContent!)) {
      tab(label);
      expect(screen.queryByLabelText(labelled("Tracker project")), label).toBeNull();
      expect(screen.queryByLabelText(labelled("Knowledge space")), label).toBeNull();
    }
  });

  test("with the tools connected, each field is there and says what it changes", () => {
    edit(keyedState(connected()), "seat:dev");
    tab("Integrations");
    // EACH CONNECTED TOOL IS A CARD named for the tool, with its real mark.
    const github = screen.getByRole("region", { name: "GitHub" });
    expect(within(github).getByText("acme-dev")).toBeDefined();
    expect(within(github).getByText("Created, waiting to be installed")).toBeDefined();
    // A seat's Slack app has no channel of its own: the seat speaks in its
    // unit's, so the section says so rather than offering a box the engine
    // refuses on every save.
    expect(screen.getByText(/speaks as its own Slack app, in its unit's channel/)).toBeDefined();
    expect(screen.queryByLabelText(labelled("Slack channel ID"))).toBeNull();
    // Already enrolled: its block exists, so nothing asks for its app to be created.
    expect(screen.queryByText(/Create its GitHub app in Integrations/)).toBeNull();
    // GITHUB NEVER READS A CODE ACCESS. The seat holds a tier, but the company
    // runs no Gitlet, and GitHub registers the seat's app with the seat's own
    // permissions, so no tier is offered as though it were the app's: the
    // app's row says where those permissions are set instead.
    expect(screen.queryByRole("heading", { name: "Code", level: 2 })).toBeNull();
    expect(screen.queryByLabelText(labelled("Code access"))).toBeNull();
    const app = within(github).getByText("acme-dev").closest(".crewlet-fact-list__row")!;
    expect(app.textContent).toContain("GitHub's Agents tab sets what it may do");
  });

  // ONE STATUS VOCABULARY: a tool's card carries the Integrations screen's own
  // roll-up, word and tone, and a seat's own app state is a row inside it.
  test("a connected tool's card says its company-wide state in the Integrations screen's words", async () => {
    edit(keyedState(connected()), "seat:dev", {
      tools: [
        {
          key: "github",
          surfaces: ["github"],
          state: "attention",
          label: "Action needed",
          reason: "",
        },
        { key: "slack", surfaces: ["slack"], state: "connected", label: "Connected", reason: "" },
      ],
    });
    tab("Integrations");
    const github = screen.getByRole("region", { name: "GitHub" });
    expect(await within(github).findByText("Action needed")).toBeDefined();
    expect(within(github).queryByText("Connected")).toBeNull();
    const slack = screen.getByRole("region", { name: "Slack" });
    expect(within(slack).getByText("Connected")).toBeDefined();
    // A tool the engine has not rolled up yet says nothing rather than guess.
    expect(
      within(screen.getByRole("region", { name: "GitLab" })).queryByText(/Connected|needed/),
    ).toBeNull();
  });

  // THE ACCESS IS GITLET'S, NOT THE SEAT'S GITHUB BLOCK'S. On a company that
  // runs Gitlet and is connected to GitHub, choosing one writes `code.access`
  // and leaves `integrations.github` alone, so it enrols nobody in GitHub;
  // naming a repository writes the block, and that does.
  test("a code access writes the seat's own code block, and only a repository enrols it in GitHub", () => {
    const doc = connected();
    doc.code = { backend: "gitlet" };
    const view = edit(keyedState(doc), "seat:sre");
    tab("Integrations");
    choose("Code access", "Review");
    expect(screen.queryByText(/Create its GitHub app in Integrations/)).toBeNull();
    apply();
    const written = seatData(view.state(), "seat:sre");
    expect(written.code).toEqual({ access: "review" });
    expect(written.integrations?.github).toBeUndefined();
    cleanup();

    edit(keyedState(doc), "seat:sre");
    tab("Integrations");
    type("New repository", "acme/api");
    fireEvent.keyDown(field("New repository"), { key: "Enter" });
    expect(screen.getByText(/Create its GitHub app in Integrations/)).toBeDefined();
  });

  // GITLET IS WHAT READS THE FIELD. A company running it caps each seat's
  // grant by its tier, so the field is there with GitHub not connected.
  test("a company hosting its own code offers a seat's code access without GitHub", () => {
    const doc = fixtureCompany();
    doc.code = { backend: "gitlet" };
    const view = edit(keyedState(doc), "seat:dev");
    tab("Integrations");
    expect(screen.getByText("GitHub and Slack: not in use.")).toBeDefined();
    choose("Code access", "Full access");
    apply();
    expect(seatData(view.state(), "seat:dev").code).toEqual({ access: "full_access" });
  });

  test("a seat with no chat app of its own says so, and a setting that names it is shown on it", () => {
    edit(keyedState(connected()), "seat:sre");
    tab("Integrations");
    expect(screen.getByText(/has no Slack app of its own/)).toBeDefined();
    tab("Advanced");
    const named = screen
      .getByText("Desk: Who gets a ticket nobody owns")
      .closest(".crewlet-fact-list__row")!.textContent;
    expect(named).toContain("This seat");
    // Where it is chosen, which is also where the builder asks for a new one.
    expect(named).toContain("Set it in Integrations.");
  });

  test("no credential reaches the page: not a mask, not a reference, not the literal half of a partial one", () => {
    const view = edit(keyedState(connected()), "seat:dev");
    // Every tab draws its own panel, so every one of them is read.
    for (const label of screen.getAllByRole("tab").map((t) => t.textContent!)) {
      tab(label);
      const html = view.container.ownerDocument.body.innerHTML;
      for (const secret of [
        "__redacted__",
        "sk-live",
        "DEV_GITHUB_KEY",
        "DEV_SLACK_SECRET",
        "TRACKER_URL",
      ]) {
        expect(html, `${label}: ${secret}`).not.toContain(secret);
      }
    }
    // What IS shown of them is their names.
    tab("Advanced");
    expect(
      screen.getByText("Tool credentials").closest(".crewlet-fact-list__row")!.textContent,
    ).toContain("tracker (TOKEN, URL)");
  });
});

describe("problems", () => {
  /**
   * Whether any control on screen points at this alert as its description.
   *
   * That is what "attached to a field" MEANS: the design system's field gives
   * its error an id and names it in the control's `aria-describedby`, so a
   * reader on the control hears it. The question used to be asked as
   * `closest(".field")`, the class the engine's own field drew, which has no
   * owner in this tree any more: the answer became null for every alert and
   * the two cases below passed while asserting nothing at all.
   */
  function describesAControl(alert: HTMLElement): boolean {
    return alert.id !== "" && document.querySelector(`[aria-describedby~="${alert.id}"]`) !== null;
  }

  // A problem about a field this form does not draw must not be attached to
  // one: it would be reported nowhere a reader can see it.
  test("a problem about a field the form does not draw is listed at the top", () => {
    // The fixture company has not connected GitHub, so the seat's GitHub
    // fields are not drawn at all: a repository the engine refuses there,
    // in the words its validator refuses it with, has no field to sit under.
    const state = checkWithProblems(keyedState(fixtureCompany()), [
      problemAt(
        ["units", 0, "roles", 1, "integrations", "github", "repos", 0],
        'units[0].roles[1].integrations.github.repos[0]: value not in the allowed set: "acme" is not a repository; give it as owner/name, which is how GitHub addresses one and how an installation lists them',
      ),
    ]);
    edit(state, "seat:dev");
    const alerts = screen.getAllByRole("alert");
    expect(alerts).toHaveLength(1);
    expect(alerts[0]!.textContent).toContain("is not a repository");
    expect(describesAControl(alerts[0]!)).toBe(false);
    cleanup();

    // The same for a unit, whose tool credentials are a fact, not a field.
    const unit = checkWithProblems(keyedState(fixtureCompany()), [
      problemAt(
        ["units", 0, "mcp_env", "tracker", "TOKEN"],
        "units[0].mcp_env.worklet.TOKEN: names no secret",
      ),
    ]);
    edit(unit, "unit:engineering");
    const unitAlerts = screen.getAllByRole("alert");
    expect(unitAlerts).toHaveLength(1);
    expect(describesAControl(unitAlerts[0]!)).toBe(false);
    cleanup();

    // A company that runs no tracker draws no project field at all.
    const noTracker = fixtureCompany();
    noTracker.tracker = { backend: "none" };
    const projectProblem = problemAt(
      ["units", 0, "roles", 1, "project"],
      'units[0].roles[1].project: "ops" is not a project key',
    );
    edit(checkWithProblems(keyedState(noTracker), [projectProblem]), "seat:dev");
    const missing = screen.getAllByRole("alert");
    expect(missing).toHaveLength(1);
    expect(missing[0]!.textContent).toContain("is not a project key");
    expect(describesAControl(missing[0]!)).toBe(false);
    cleanup();

    // The same for a unit, whose space field is not drawn either.
    const noKnowledge = fixtureCompany();
    noKnowledge.knowledge = { backend: "none" };
    const spaceProblem = problemAt(["units", 0, "space"], 'units[0].space: "TS" is reserved');
    edit(checkWithProblems(keyedState(noKnowledge), [spaceProblem]), "unit:engineering");
    const spaceAlerts = screen.getAllByRole("alert");
    expect(spaceAlerts).toHaveLength(1);
    expect(describesAControl(spaceAlerts[0]!)).toBe(false);
    cleanup();

    // On Worklet, which the fixture runs, the same problem
    // sits under the field that wrote it.
    edit(checkWithProblems(keyedState(fixtureCompany()), [projectProblem]), "seat:dev");
    tab("Work");
    const drawn = screen.getAllByRole("alert");
    expect(drawn).toHaveLength(1);
    expect(errorOf(field("Tracker project"))).toBe(drawn[0]);
  });

  test("a schedule problem is shown in the schedules panel, where the toggle that fixes it is", () => {
    const state = checkWithProblems(keyedState(fixtureCompany()), [
      problemAt(
        ["units", 0, "schedules", 0],
        "units[0].schedules[0]: schedule has no runner: the effective lead is a human seat",
      ),
    ]);
    edit(state, "unit:engineering");
    tab("Work");
    const panel = screen.getByRole("heading", { name: "Schedules" }).closest("section")!;
    expect(within(panel as HTMLElement).getByRole("alert").textContent).toContain(
      "schedule has no runner",
    );
  });

  // A problem that reaches the top is usually about something the builder does
  // not author, so the link it carries is the only thing on screen saying
  // where it is fixed. A human seat draws no schedules panel at all.
  test("a problem the form cannot place keeps the link that says where it is fixed", () => {
    const doc = fixtureCompany();
    doc.units![0]!.roles![1] = {
      name: "Dev",
      kind: "human",
      contact: { github_login: "dev" },
      schedules: [{ name: "digest", cron: "0 8 * * *", task: "Digest" }],
    };
    const state = checkWithProblems(keyedState(doc), [
      problemAt(
        ["units", 0, "roles", 1, "schedules"],
        "units[0].roles[1]: a human seat must not carry schedules",
      ),
    ]);
    edit(state, "seat:dev");
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain("must not carry schedules");
    expect(within(alert).getByRole("link", { name: "Open Schedules" }).getAttribute("href")).toBe(
      "#/company/schedules",
    );
  });

  // The engine takes a draft with warnings; a field's error slot says it is
  // refused (critical, invalid, an alert). So a warning names its path at the
  // top, in the caution tone, and a refusal beside it stays a refusal.
  test("a warning is a caution at the top, never a field's error", () => {
    const warned = checkWithWarnings(keyedState(fixtureCompany()), [
      warningAt(["units", 0, "children", 0, "lead"], "units[0].children[0].lead: names no seat"),
    ]);
    edit(warned, "unit:platform");
    tab("Leadership");
    const lead = field("Reports to");
    expect(lead.getAttribute("aria-invalid")).toBeNull();
    expect(errorOf(lead)).toBeNull();
    expect(screen.queryAllByRole("alert")).toHaveLength(0);
    // In the caution tone, not the critical one: a warning is a thing to look
    // at, and drawing it in the refusal colour makes every save look refused.
    // The tone is asked of the design system rather than named by its class.
    const said = screen.getByText(/names no seat/);
    const caution = said.closest(`.${drawnClasses(Callout, { children: "" })[0]}`)!;
    expect(
      isDrawnAs(caution, Callout, { variant: "warning", children: "" }, { children: "" }),
    ).toBe(true);
  });

  // THE ENGINE REFUSES A CEILING AT ITS WINDOW'S KEY, so the refusal sits
  // under that window's box and no other: a daily ceiling of 0 blamed on the
  // monthly box is an operator correcting the wrong number.
  test("a refused ceiling sits beside its own window's box", () => {
    const state = checkWithProblems(keyedState(fixtureCompany()), [
      problemAt(
        ["units", 0, "roles", 1, "token_budget", "week"],
        "units[0].roles[1].token_budget.week: must be at least 1 token",
      ),
    ]);
    edit(state, "seat:dev");
    tab("Model");
    expect(errorOf(field("Weekly"))?.textContent).toContain("must be at least 1");
    expect(errorOf(field("Daily"))).toBeNull();
    expect(errorOf(field("Monthly"))).toBeNull();
  });

  test("a problem sits beside the field it names, and the rest are listed at the top", () => {
    const state = checkWithProblems(keyedState(fixtureCompany()), [
      problemAt(["units", 0, "roles", 1, "goal"], "units[0].roles[1].goal: too vague to act on"),
      problemAt(
        ["units", 0, "roles", 1, "mcp_limits"],
        "units[0].roles[1].mcp_limits: names no server",
      ),
    ]);
    edit(state, "seat:dev");
    expect(errorOf(field("Goal"))?.textContent).toContain("too vague to act on");
    // AND THE REST ARE LISTED AT THE TOP: an alert no field points at.
    const top = screen
      .getAllByRole("alert")
      .find((alert) => alert.textContent?.includes("names no server"));
    expect(top).toBeDefined();
    expect(describesAControl(top!)).toBe(false);
    // And the one that DOES sit beside a field answers the other way, which is
    // what stops the two cases above passing over an answer of "never".
    const beside = errorOf(field("Goal"));
    expect(beside).toBeDefined();
    expect(describesAControl(beside!)).toBe(true);
  });
});

describe("a unit", () => {
  test("the lead shows the lead it would inherit, and a lead change applies with the rest", () => {
    const state = keyedState(fixtureCompany());
    const view = edit(state, "unit:platform");
    tab("Leadership");
    expect(field("Reports to").textContent).toBe(
      "No one (inherits VP Engineering from Engineering)",
    );
    choose("Reports to", "SRE");
    tab("Profile");
    type("Purpose", "Keep it running");
    apply();
    expect(view.state().log.ops).toHaveLength(1);
    const found = locate(view.state().draft, "unit:platform");
    // The lead is written as the seat's handle, which is what the engine reads.
    expect(found?.kind === "unit" && found.node.data).toMatchObject({
      lead: "sre",
      purpose: "Keep it running",
    });
  });

  // A unit's key is shown and never edited once saved; a unit this draft
  // created takes its key until the save, held to the grammar and the
  // company's identities as it is typed.
  test("an existing unit's key is read-only; a new unit's is checked as it is typed", () => {
    edit(keyedState(fixtureCompany()), "unit:platform");
    expect(screen.queryByLabelText(labelled("Key"))).toBeNull();
    expect(screen.getByText(/A unit's key is its identity/)).toBeDefined();
    cleanup();
    const added = builderReducer(keyedState(fixtureCompany()), {
      type: "record",
      intent: {
        type: "addUnit",
        key: "new:ops",
        placement: { parent: COMPANY_KEY, after: null },
        data: { name: "Ops", id: "ops" },
      },
    });
    const view = edit(added, "new:ops");
    type("Key", "sales");
    expect(shownReason("sales already names a seat or a unit.")).toBeDefined();
    expect(applyRefuses()).toBe(true);
    type("Key", "operations");
    apply();
    const found = locate(view.state().draft, "new:ops");
    expect(found?.kind === "unit" && found.node.data.id).toBe("operations");
  });

  /*
   * ONE ROW OF CHIPS, THE CONSOLE'S: a chip per name the engine knows, and a
   * Custom chip whose box opens in the row after it. Every answer is on screen
   * at once, where the box before it offered the names behind a click.
   */
  test("the nine names the engine knows are chips, and choosing one sets the type", () => {
    const view = edit(keyedState(fixtureCompany()), "unit:platform");
    const row = screen.getByRole("radiogroup", { name: "Unit type" });
    expect(
      within(row)
        .getAllByRole("radio")
        .map((chip) => chip.textContent),
    ).toEqual([
      "Division",
      "Department",
      "Group",
      "Team",
      "Squad",
      "Pod",
      "Guild",
      "Chapter",
      "Unit",
      "Custom",
    ]);
    fireEvent.click(within(row).getByRole("radio", { name: "Department" }));
    apply();
    const found = locate(view.state().draft, "unit:platform");
    expect(found?.kind === "unit" && found.node.data.type).toBe("department");
  });

  // A UNIT THAT NAMES NO TYPE IS A TEAM to the engine, so that is the chip on.
  test("a unit with no type shows the engine's default, Team, as the chosen chip", () => {
    edit(keyedState(fixtureCompany()), "unit:platform");
    const row = screen.getByRole("radiogroup", { name: "Unit type" });
    expect(within(row).getByRole("radio", { name: "Team" }).getAttribute("aria-checked")).toBe(
      "true",
    );
  });

  test("a unit type the engine does not name is typed in the Custom chip's box", () => {
    const view = edit(keyedState(fixtureCompany()), "unit:platform");
    expect(screen.queryByRole("textbox", { name: "Custom type" })).toBeNull();
    fireEvent.click(screen.getByRole("radio", { name: "Custom" }));
    const box = screen.getByRole("textbox", { name: "Custom type" });
    // The reader is put in the box the chip asked for.
    expect(document.activeElement).toBe(box);
    fireEvent.change(box, { target: { value: "tribe" } });
    apply();
    const found = locate(view.state().draft, "unit:platform");
    expect(found?.kind === "unit" && found.node.data.type).toBe("tribe");
  });

  // A TYPE ALREADY CUSTOM opens with its box, so the value is never hidden.
  test("a unit whose type is custom opens with Custom chosen and its box holding the type", () => {
    const doc = fixtureCompany();
    doc.units![0]!.type = "tribe";
    edit(keyedState(doc), `unit:${doc.units![0]!.id}` as NodeKey);
    expect(screen.getByRole("radio", { name: "Custom" }).getAttribute("aria-checked")).toBe("true");
    expect((screen.getByRole("textbox", { name: "Custom type" }) as HTMLInputElement).value).toBe(
      "tribe",
    );
  });

  // A MASK IS RESTORED BY THE UNIT'S KEY, which a rename does not move, so a
  // unit holding a literal credential renames like any other.
  test("renaming a unit with a masked literal credential asks nothing and keeps the mask", () => {
    const doc = fixtureCompany();
    doc.units![0]!.mcp_env = { tracker: { TOKEN: "__redacted__" } };
    const view = edit(keyedState(doc), "unit:engineering");
    type("Name", "Product Engineering");
    expect(screen.queryByText(/Move these credentials to Secrets/)).toBeNull();
    expect(applyRefuses()).toBe(false);
    apply();
    const found = locate(view.state().draft, "unit:engineering");
    expect(found?.kind === "unit" && found.node.data).toMatchObject({
      name: "Product Engineering",
      id: "engineering",
      mcp_env: { tracker: { TOKEN: "__redacted__" } },
    });
  });

  test("a unit's schedule says when it runs and who runs it", () => {
    const doc = fixtureCompany();
    doc.units![0]!.schedules!.push({ name: "triage", cron: "0 * * * *", task: "Triage the queue" });
    edit(keyedState(doc), "unit:engineering");
    tab("Work");
    const standup = screen.getByRole("checkbox", { name: "Enabled: standup" });
    const triage = screen.getByRole("checkbox", { name: "Enabled: triage" });
    const described = (box: HTMLElement) =>
      document.getElementById(box.getAttribute("aria-describedby") ?? "")?.textContent;
    expect(described(standup)).toBe("0 9 * * 1-5, run by the unit lead. Run standup");
    expect(described(triage)).toBe("0 * * * *, run by each agent member. Triage the queue");
  });

  test("an empty channel says what the unit inherits, as the check reported it", () => {
    const doc = fixtureCompany();
    doc.units![0]!.channel = "eng";
    edit(keyedState(doc, { units: { "units[0]": { channel: "eng" } } }), "unit:platform");
    tab("Leadership");
    const channel = field("Channel") as HTMLInputElement;
    expect(channel.placeholder).toBe("eng");
    expect(screen.getByText("Empty inherits eng from Engineering.")).toBeDefined();
  });

  test("a unit schedule is toggled as part of the edit", () => {
    const view = edit(keyedState(fixtureCompany()), "unit:engineering");
    tab("Work");
    fireEvent.click(screen.getByRole("checkbox", { name: "Enabled: standup" }));
    expect(screen.getByText(/^References( \(optional\))?$/)).toBeDefined();
    expect(screen.getByText("Free-text references, not a read scope.")).toBeDefined();
    apply();
    const found = locate(view.state().draft, "unit:engineering");
    expect(found?.kind === "unit" && found.node.data.schedules?.[0]?.enabled).toBe(false);
  });
});

// "Edit reports" is about one field of a long form, and "Choose another
// seat" in a unit's lead chip about another: each opens the editor on that
// field rather than on the name at the top.
describe("opening at a part of the form", () => {
  test("a seat opened at its reports starts on Manages, and one opened plainly on its name", () => {
    edit(keyedState(fixtureCompany()), "seat:dev", {}, "reports");
    expect(document.activeElement).toBe(screen.getByRole("combobox", { name: /^Manages/ }));
    cleanup();
    edit(keyedState(fixtureCompany()), "seat:dev");
    expect(document.activeElement).toBe(field("Name"));
  });

  test("a unit opened at its leadership starts on its lead", () => {
    edit(keyedState(fixtureCompany()), "unit:sales", {}, "leadership");
    expect(document.activeElement).toBe(field("Reports to"));
  });
});

describe("the company's name", () => {
  // THE PRINCIPLES ARE WRITTEN ON COMPANY › PRINCIPLES, so the company's form
  // here holds its name alone and says where the rest is written.
  test("the form holds the name alone, and points to where the principles are written", () => {
    edit(keyedState(fixtureCompany()), COMPANY_KEY);
    expect(field("Company name")).toBeDefined();
    for (const label of ["Mission", "Vision", "Policies"]) {
      expect(screen.queryByLabelText(labelled(label))).toBeNull();
    }
    expect(screen.getByRole("link", { name: "Company › Principles" }).getAttribute("href")).toBe(
      "#/company/principles",
    );
  });

  test("renaming the company needs its consequences confirmed before Apply", () => {
    const view = edit(keyedState(fixtureCompany()), COMPANY_KEY);
    type("Company name", "Acme Labs");
    expect(applyRefuses()).toBe(true);
    // The same sentence the review asks the operator to accept before a save,
    // so the two cannot come to describe one consequence two ways.
    expect(screen.getByText(ACKNOWLEDGEMENT_TEXT.company_rename)).toBeDefined();
    fireEvent.click(
      screen.getByRole("checkbox", { name: "I understand what renaming the company does" }),
    );
    expect(applyRefuses()).toBe(false);
    apply();
    expect(view.state().draft.company.name).toBe("Acme Labs");
    expect(view.state().log.ops).toHaveLength(1);
  });

  // The acknowledgement is about what THIS Apply does: a name the draft
  // already carries, or one the document stored with a space around it, is
  // not a rename of a form nobody typed in.
  test("a company form left as it opened asks nothing, and renames nothing", () => {
    const renamed = builderReducer(keyedState(fixtureCompany()), {
      type: "record",
      intent: { type: "updateCompany", set: [{ path: ["name"], value: "Acme Labs" }] },
    });
    const view = edit(renamed, COMPANY_KEY);
    expect(screen.queryByRole("checkbox", { name: /renaming the company/ })).toBeNull();
    apply();
    expect(view.state().log.ops).toHaveLength(1);
    cleanup();

    const padded = { ...fixtureCompany(), name: " Acme" };
    const second = edit(keyedState(padded), COMPANY_KEY);
    expect(screen.queryByRole("checkbox", { name: /renaming the company/ })).toBeNull();
    apply();
    expect(second.state().draft.company.name).toBe(" Acme");
    expect(second.state().log.ops).toHaveLength(0);
    cleanup();

    // Taking the space out IS a rename: the engine derives agent ids from the
    // name exactly as stored.
    edit(keyedState(padded), COMPANY_KEY);
    type("Company name", "Acme");
    expect(
      screen.getByRole("checkbox", { name: "I understand what renaming the company does" }),
    ).toBeDefined();
  });
});

// Q9: EVERY MODEL PICKER OFFERS THE SAME TWO GROUPS, the fleets above the
// models, and a fleet stands alone in a chain as the engine requires.
describe("a seat's model pickers offer the fleets, then the models", () => {
  const member = (entry: string, state: FleetMember["state"]): FleetMember => ({
    entry,
    kind: "plan",
    state,
    until: null,
    why: "",
    share: null,
    overflow: false,
    last_served_at: null,
    serving: [],
    unlisted_serving: 0,
    unlisted_homes: 0,
  });
  const fleet = (key: string, name: string, members: FleetMember[], is_default = false): Fleet => ({
    key,
    name,
    is_default,
    harness: members.length ? "claude-code" : "",
    strategy: "balanced",
    threshold_points: 5,
    spread: null,
    members,
  });
  const FLEETS: FleetsAnswer = {
    reading: "admin",
    fleets: [
      fleet("default-fleet", "default-fleet", [], true),
      fleet("claude-opus", "Claude Opus", [member("smart", "available"), member("fast", "limit")]),
    ],
    assignments: [],
  };
  /** The connected company with the dev seat's model fields set as a case writes them. */
  const seatWith = (fields: Partial<ConfigRole>) => {
    const doc = connected();
    Object.assign(doc.units![0]!.roles![1]!, fields);
    return doc;
  };
  const open = async (name: RegExp) => {
    fireEvent.click(screen.getByRole("combobox", { name }));
    await screen.findByRole("option", { name: /^Fleet · Claude Opus/ });
    return screen.getByRole("listbox");
  };
  const pick = (name: RegExp) => fireEvent.mouseDown(screen.getByRole("option", { name }));
  const chips = (label: string) => screen.getByRole("list", { name: `Chosen: ${label}` });

  test("the Fleets group comes before the Models group, and an empty fleet is offered and taken", async () => {
    const view = edit(keyedState(connected()), "seat:dev", { fleets: FLEETS });
    tab("Model");
    const list = await open(/^Providers/);
    expect(within(list).getAllByRole("group")).toEqual([
      within(list).getByRole("group", { name: "Fleets" }),
      within(list).getByRole("group", { name: "Models" }),
    ]);
    expect(
      within(list)
        .getAllByRole("option")
        .map((o) => o.textContent),
    ).toEqual([
      "Fleet · default-fleetDefault · No members yet",
      "Fleet · Claude Opus1 of 2 members have room",
      "smart",
      "fast",
    ]);
    pick(/^Fleet · default-fleet/);
    expect(chips("Model providers").textContent).toContain("Fleet · default-fleet");
    apply();
    expect(seatData(view.state(), "seat:dev").llm).toBe("fleet:default-fleet");
  });

  test("picking a fleet makes it the whole chain, and picking a model replaces the fleet", async () => {
    const view = edit(keyedState(seatWith({ llm: ["smart", "fast"] })), "seat:dev", {
      fleets: FLEETS,
    });
    tab("Model");
    await open(/^Providers/);
    pick(/^Fleet · Claude Opus/);
    expect(within(chips("Model providers")).getAllByRole("listitem")).toHaveLength(1);
    expect(chips("Model providers").textContent).toContain("Fleet · Claude Opus");
    pick(/^smart/);
    expect(chips("Model providers").textContent).not.toContain("Fleet");
    expect(chips("Model providers").textContent).toContain("smart");
    apply();
    expect(seatData(view.state(), "seat:dev").llm).toEqual(["smart"]);
  });

  test("a job's own picker takes a fleet alone, written as the scalar the engine reads", async () => {
    const view = edit(keyedState(seatWith({ llm_review: ["smart", "fast"] })), "seat:dev", {
      fleets: FLEETS,
    });
    tab("Model");
    await open(/^Reviewer/);
    pick(/^Fleet · Claude Opus/);
    apply();
    expect(seatData(view.state(), "seat:dev").llm_review).toBe("fleet:claude-opus");
  });

  test("a fleet written in a list, or one that does not exist, says the engine's refusal on its field", async () => {
    edit(
      keyedState(seatWith({ llm: ["fleet:claude-opus", "smart"], llm_review: "fleet:gone" })),
      "seat:dev",
      { fleets: FLEETS },
    );
    tab("Model");
    expect(await screen.findByText("gone is not a fleet", { exact: false })).toBeDefined();
    expect(
      screen.getByText("A fleet stands alone: choose the fleet or a list of models", {
        exact: false,
      }),
    ).toBeDefined();
  });

  test("a written fleet reads as its fleet's name, in a field and in a per-phase mapping", async () => {
    edit(
      keyedState(
        seatWith({
          llm: { default: "fleet:claude-opus", review: "smart" },
          llm_intake: "fleet:claude-opus",
        }),
      ),
      "seat:dev",
      { fleets: FLEETS },
    );
    tab("Model");
    await waitFor(() =>
      expect(chips("Intake model providers").textContent).toContain("Fleet · Claude Opus"),
    );
    expect(chips("Intake model providers").textContent).not.toContain("fleet:");
    const fact = screen.getByText(/^default: /);
    expect(fact.textContent).toBe("default: Fleet · Claude Opus");
  });
});
