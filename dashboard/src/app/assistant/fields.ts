/**
 * How a screen's fields are read: what is a field, the label it is named by,
 * and whether it is drawn. One reading for the view outline (`view.ts`) and a
 * spotlight that rings a field by that name; a field's value is never read.
 */

import {
  ASSISTANT_PAGE_DRAFT_SECRET_PATH,
  type AssistantViewFieldKind,
} from "~/contract/assistant.ts";

/** The attribute that keeps a subtree out of the outline. */
export const PRIVATE_ATTRIBUTE = "data-assistant-private";

const SECRET = new RegExp(ASSISTANT_PAGE_DRAFT_SECRET_PATH);
const SECRET_AUTOCOMPLETE = new Set(["current-password", "new-password", "one-time-code"]);
const CONTROL = /[\u0000-\u001f\u007f-\u009f]/g;

/** Text as one line, its runs of space folded. */
export function fold(text: string): string {
  return text.replace(CONTROL, " ").replace(/\s+/g, " ").trim();
}

/** Whether an element is drawn: not hidden, inert, `display: none` or invisible. */
export function shown(el: Element): boolean {
  if (el.hasAttribute("hidden") || el.getAttribute("aria-hidden") === "true") return false;
  if (el.hasAttribute("inert") || el.tagName === "TEMPLATE") return false;
  const check = (el as HTMLElement).checkVisibility;
  if (typeof check === "function") return check.call(el, { visibilityProperty: true });
  const style = el.ownerDocument.defaultView?.getComputedStyle(el);
  return !style || (style.display !== "none" && style.visibility !== "hidden");
}

export function isPrivate(el: Element): boolean {
  return el.hasAttribute(PRIVATE_ATTRIBUTE);
}

/** A form control, whose text is a value and never read. */
function isControl(el: Element): boolean {
  return (
    el.tagName === "INPUT" ||
    el.tagName === "TEXTAREA" ||
    el.tagName === "SELECT" ||
    (el as HTMLElement).isContentEditable === true ||
    el.getAttribute("contenteditable") === "true"
  );
}

/** The text a person reads in `el`: its drawn text, never a control's value or a private subtree. */
export function textOf(el: Element): string {
  let out = "";
  for (const node of Array.from(el.childNodes)) {
    if (node.nodeType === 3) out += node.textContent ?? "";
    else if (node.nodeType === 1) {
      const child = node as Element;
      if (isControl(child) || isPrivate(child) || !shown(child)) continue;
      if (child.tagName === "SVG" || child.tagName === "svg") {
        out += ` ${child.getAttribute("aria-label") ?? ""} `;
        continue;
      }
      const label = child.getAttribute("aria-label");
      out += ` ${label ?? textOf(child)} `;
    }
  }
  return out;
}

/** The text of the elements an id list names (`aria-labelledby`). */
export function byIds(el: Element, ids: string | null): string {
  if (!ids) return "";
  const doc = el.ownerDocument;
  return ids
    .split(/\s+/)
    .map((id) => doc.getElementById(id))
    .filter((e): e is HTMLElement => e !== null && !isPrivate(e))
    .map((e) => e.getAttribute("aria-label") ?? textOf(e))
    .join(" ");
}

/** A field's label: its own naming, else the label that names it, else its placeholder or title. */
export function labelOf(el: Element): string {
  const own = byIds(el, el.getAttribute("aria-labelledby")) || el.getAttribute("aria-label");
  if (own) return own;
  const labels = (el as HTMLInputElement).labels;
  if (labels && labels.length > 0) return Array.from(labels).map(textOf).join(" ");
  return el.getAttribute("placeholder") ?? el.getAttribute("title") ?? "";
}

/** A field's kind, and whether it is a field at all. */
export function fieldKind(el: Element): AssistantViewFieldKind | null {
  const role = el.getAttribute("role");
  if (role === "combobox" || role === "listbox") return "choice";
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
    case "combobox":
    case "listbox":
    case "radiogroup":
    case "slider":
      return "choice";
    case "checkbox":
    case "switch":
      return "check";
  }
  return null;
}

/** What may be a field; [fieldKind] says which of them is one. */
const FIELD_LIKE =
  'input, textarea, select, [role="combobox"], [role="listbox"], [role="switch"], [role="checkbox"], [role="radiogroup"], [role="slider"], [role="textbox"], [role="searchbox"], [role="spinbutton"]';

/**
 * The fields `root` draws under any of `names`, each matched by the label the
 * outline names it with, in any case: what a spotlight by label rings. A
 * hidden or private field is never one.
 */
export function fieldsNamed(root: Element, names: readonly string[]): Element[] {
  const wanted = new Set(names.map((n) => fold(n).toLowerCase()));
  return Array.from(root.querySelectorAll(FIELD_LIKE)).filter(
    (el) =>
      fieldKind(el) !== null &&
      wanted.has(fold(labelOf(el)).toLowerCase()) &&
      el.closest(`[${PRIVATE_ATTRIBUTE}], [aria-hidden="true"], [inert]`) === null &&
      shown(el),
  );
}

const SECTION_LIKE = "section, fieldset, [role='region'], [role='group']";

/**
 * The sections of root a change shows in where none of its fields is drawn:
 * each section, region or group whose own name, legend or first heading is
 * one of names, the innermost of nested ones.
 */
export function sectionsNamed(root: Element, names: readonly string[]): Element[] {
  const wanted = new Set(names.map((n) => fold(n).toLowerCase()));
  const named = Array.from(root.querySelectorAll(SECTION_LIKE)).filter((el) => {
    const heading = el.querySelector(":scope > legend, h1, h2, h3, h4");
    const name = fold(labelOf(el) || heading?.textContent || "").toLowerCase();
    return (
      name !== "" &&
      wanted.has(name) &&
      el.closest(`[${PRIVATE_ATTRIBUTE}], [aria-hidden="true"], [inert]`) === null &&
      shown(el)
    );
  });
  return named.filter((el) => !named.some((other) => other !== el && el.contains(other)));
}
