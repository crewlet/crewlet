/**
 * How a screen is read by name: what is a field, what each control, heading
 * and section is named, and whether it is drawn. One reading for the view
 * outline (`view.ts`) and a spotlight that rings a field or a section by that
 * name; a field's value is never read.
 *
 * A NAME is the first of its sources that says anything: the elements
 * `aria-labelledby` lists, `aria-label`, then what each kind of element falls
 * back on. A blank source names nothing.
 */

import {
  ASSISTANT_PAGE_DRAFT_SECRET_PATH,
  type AssistantViewFieldKind,
} from "~/contract/assistant.ts";

/**
 * The attribute that keeps a subtree out of the outline: the page's subtree,
 * not a component's. The kit draws a dialog or a menu opened from inside one
 * outside it, unless a `LayerHost` inside the subtree takes it.
 */
export const PRIVATE_ATTRIBUTE = "data-assistant-private";

/**
 * What marks an element that draws words of a turn: private where `emails`, the engine's mark on
 * the row they came from, says that the turn held one. Such words can repeat the email, which Ask
 * Crewlet never reads, so the outline of an open screen may not carry them to it either.
 */
export function emailWords(emails: string | boolean | undefined): {
  [PRIVATE_ATTRIBUTE]?: "";
} {
  return emails ? { [PRIVATE_ATTRIBUTE]: "" } : {};
}

const SECRET = new RegExp(ASSISTANT_PAGE_DRAFT_SECRET_PATH);
const SECRET_AUTOCOMPLETE = new Set(["current-password", "new-password", "one-time-code"]);
const CONTROL = /[\u0000-\u001f\u007f-\u009f]/g;

/** Text as one line, its runs of space folded. */
export function fold(text: string): string {
  return text.replace(CONTROL, " ").replace(/\s+/g, " ").trim();
}

/**
 * Whether an element is drawn: not hidden, inert, `display: none` or invisible.
 * A box drawn as its contents (`display: contents`) is drawn where what holds
 * it is: a browser's `checkVisibility` says it is not, having no box to show.
 */
export function shown(el: Element): boolean {
  if (el.hasAttribute("hidden") || el.getAttribute("aria-hidden") === "true") return false;
  if (el.hasAttribute("inert") || el.tagName === "TEMPLATE") return false;
  const check = (el as HTMLElement).checkVisibility;
  if (typeof check === "function" && check.call(el, { visibilityProperty: true })) return true;
  const style = el.ownerDocument.defaultView?.getComputedStyle(el);
  if (style?.display === "contents") {
    const holder = el.parentElement;
    return style.visibility !== "hidden" && (holder === null || shown(holder));
  }
  if (typeof check === "function") return false;
  return !style || (style.display !== "none" && style.visibility !== "hidden");
}

/**
 * Whether `el` is in a private subtree: its root, or anything below it. Asked
 * of what an id, a label or a query finds. A walk down the page stops at the
 * root, so it asks each element for its own mark alone.
 */
export function isPrivate(el: Element): boolean {
  return el.closest(`[${PRIVATE_ATTRIBUTE}]`) !== null;
}

/**
 * Whether a walk down the page would reach `el`, which a query found: it is
 * drawn, and neither it nor what holds it is private, hidden or inert.
 */
export function reachable(el: Element): boolean {
  return el.closest(`[${PRIVATE_ATTRIBUTE}], [aria-hidden="true"], [inert]`) === null && shown(el);
}

/** What opens a list to choose from, and draws what was chosen as its own text. */
const PICKER = '[role="combobox"], [aria-haspopup="listbox"]';

/** A form control, whose text is a value and never read. */
function isControl(el: Element): boolean {
  return (
    el.matches(`input, textarea, select, ${PICKER}`) ||
    (el as HTMLElement).isContentEditable === true ||
    el.getAttribute("contenteditable") === "true"
  );
}

/** What an attribute says, as one line: "" where it is missing or blank. */
function says(el: Element, attribute: string): string {
  return fold(el.getAttribute(attribute) ?? "");
}

/** The text `el` draws, spaced as it is written: never a control's value or a private subtree. */
function drawnIn(el: Element): string {
  let out = "";
  for (const node of Array.from(el.childNodes)) {
    if (node.nodeType === 3) out += node.textContent ?? "";
    else if (node.nodeType === 1) {
      const child = node as Element;
      if (isControl(child) || child.hasAttribute(PRIVATE_ATTRIBUTE) || !shown(child)) continue;
      const drawing = child.tagName === "SVG" || child.tagName === "svg";
      out += ` ${says(child, "aria-label") || (drawing ? "" : drawnIn(child))} `;
    }
  }
  return out;
}

/** The text a person reads in `el`, as one line ([drawnIn]). */
export function textOf(el: Element): string {
  return fold(drawnIn(el));
}

/**
 * What `els` name another element, as its labels or its legend: each one's own
 * label, else its text. One in a private subtree names nothing.
 */
function namesFrom(els: Iterable<Element>): string {
  return Array.from(els)
    .filter((el) => !isPrivate(el))
    .map((el) => says(el, "aria-label") || textOf(el))
    .filter(Boolean)
    .join(" ");
}

/** What the elements `attribute` lists by id say (`aria-labelledby`). */
export function byIds(el: Element, attribute: string): string {
  const ids = says(el, attribute).split(" ");
  return namesFrom(
    ids.map((id) => el.ownerDocument.getElementById(id)).filter((found) => found !== null),
  );
}

/** The name an element is given, by the elements it lists or in words of its own. */
function givenName(el: Element): string {
  return byIds(el, "aria-labelledby") || says(el, "aria-label");
}

/** A field's label: the name it is given, else its `<label>`s', its placeholder or its title. */
export function labelOf(el: Element): string {
  return (
    givenName(el) ||
    namesFrom((el as HTMLInputElement).labels ?? []) ||
    says(el, "placeholder") ||
    says(el, "title")
  );
}

/**
 * The name of a control or a heading: the one it is given, else the text it
 * draws or its title. A `<label>` over a button is not asked: a person reads
 * the button's own words.
 */
export function nameOf(el: Element): string {
  return givenName(el) || textOf(el) || says(el, "title");
}

/** The name of a section: the one it is given, else its legend's. */
export function sectionName(el: Element): string {
  const given = givenName(el);
  const legend = given === "" ? el.querySelector(":scope > legend") : null;
  return legend ? namesFrom([legend]) : given;
}

/** A field's kind, and whether it is a field at all. */
export function fieldKind(el: Element): AssistantViewFieldKind | null {
  const role = el.getAttribute("role");
  if (role === "listbox" || el.matches(PICKER)) return "choice";
  if (role === "switch" || role === "checkbox") return "check";
  if (el.tagName === "INPUT") {
    const input = el as HTMLInputElement;
    switch (input.type) {
      case "hidden":
      case "submit":
      case "button":
      case "reset":
      case "image":
        return null;
      case "password":
        return "secret";
      case "checkbox":
      case "radio":
        return "check";
      case "file":
        return "file";
    }
    const named = `${input.name} ${input.id}`.toLowerCase().split(/\s+/);
    if (SECRET_AUTOCOMPLETE.has(input.autocomplete) || named.some((n) => n && SECRET.test(n))) {
      return "secret";
    }
    return "text";
  }
  if (el.tagName === "TEXTAREA") return "text";
  if (el.tagName === "SELECT") return "choice";
  switch (role) {
    case "textbox":
    case "searchbox":
    case "spinbutton":
      return "text";
    case "radiogroup":
    case "slider":
      return "choice";
  }
  return null;
}

/** What may be a field; [fieldKind] says which of them is one. */
const FIELD_LIKE = `input, textarea, select, ${PICKER}, [role="listbox"], [role="switch"], [role="checkbox"], [role="radiogroup"], [role="slider"], [role="textbox"], [role="searchbox"], [role="spinbutton"]`;

const SECTION_LIKE = "section, fieldset, [role='region'], [role='group']";

/**
 * What `root` draws that `selector` finds and `read` names as one of `names`,
 * in any case. One that is hidden or private is never among them.
 */
function named(
  root: Element,
  selector: string,
  names: readonly string[],
  read: (el: Element) => string,
): Element[] {
  const wanted = new Set(names.map((n) => fold(n).toLowerCase()).filter(Boolean));
  return Array.from(root.querySelectorAll(selector)).filter(
    (el) => wanted.has(read(el).toLowerCase()) && reachable(el),
  );
}

/**
 * The fields `root` draws under any of `names`, each matched by the label the
 * outline names it with: what a spotlight by label rings.
 */
export function fieldsNamed(root: Element, names: readonly string[]): Element[] {
  return named(root, FIELD_LIKE, names, (el) => (fieldKind(el) === null ? "" : labelOf(el)));
}

/**
 * The sections of root a change shows in where none of its fields is drawn:
 * each section, region or group the outline names as one of names, by its own
 * name or its first heading's, the innermost of nested ones.
 */
export function sectionsNamed(root: Element, names: readonly string[]): Element[] {
  const found = named(root, SECTION_LIKE, names, (el) => {
    const heading = Array.from(el.querySelectorAll("h1, h2, h3, h4")).find(reachable);
    return sectionName(el) || (heading ? nameOf(heading) : "");
  });
  return found.filter((el) => !found.some((other) => other !== el && el.contains(other)));
}
