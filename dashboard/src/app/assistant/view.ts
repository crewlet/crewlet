/**
 * An outline of what the screen shows, for the page context: built once and
 * generically from the rendered accessibility tree (each element's role and
 * accessible name), so every screen has one with no code of its own.
 *
 * It lists headings and named sections; fields with their label, kind,
 * whether they are required, filled, disabled, and the error they show;
 * buttons and links; tabs and steps with the current one; and notices. An
 * open dialog comes first. Hidden elements are skipped.
 *
 * NEVER A VALUE: a field says only filled or empty, the text inside a field is
 * never read, and a subtree marked `data-assistant-private` is left out
 * whole: it names nothing, fills no field and marks no step outside it. The
 * outline goes to the model provider with the rest of the context.
 */

import {
  ASSISTANT_PAGE_VIEW_ERROR_MAX_RUNES,
  ASSISTANT_PAGE_VIEW_MAX_BYTES,
  ASSISTANT_PAGE_VIEW_MAX_NODES,
  ASSISTANT_PAGE_VIEW_NAME_MAX_RUNES,
  type AssistantPageContext,
  type AssistantPageView,
  type AssistantViewFieldKind,
  type AssistantViewNode,
} from "~/contract/assistant.ts";
import { pageContextFits, wireBytes } from "~/protocol/assistantWire.ts";
import { oneLine } from "~/lib/format.ts";
import { SCREEN_SCROLL_ID } from "~/lib/scroller.ts";
import {
  byIds,
  fieldKind,
  isPrivate,
  labelOf,
  nameOf,
  PRIVATE_ATTRIBUTE,
  reachable,
  sectionName,
  shown,
  textOf,
} from "./fields.ts";

/** Nesting past this is a layout, not an outline (`wire.pageViewMaxDepth`). */
const MAX_DEPTH = 8;

/** Text cut to `max` characters at a whole character, its runs of space folded. */
function clip(text: string, max: number): string {
  const runes = [...oneLine(text)];
  return runes.length <= max ? runes.join("") : `${runes.slice(0, max - 1).join("")}…`;
}

/** What is chosen in a group or a list of options. */
const CHOSEN = '[aria-checked="true"], [aria-selected="true"], input:checked';

/** Whether `node` shows any words but a private subtree's or a placeholder's. */
function written(node: Node): boolean {
  if (node.nodeType === 3) return oneLine(node.textContent ?? "") !== "";
  if (node.nodeType !== 1) return false;
  const el = node as Element;
  if (!shown(el) || el.matches(`[${PRIVATE_ATTRIBUTE}], .is-placeholder`)) return false;
  return Array.from(el.childNodes).some(written);
}

/**
 * Whether a field holds a value, read without ever keeping the value. One
 * that only a private subtree shows is not told: the field reads as empty.
 */
function filledOf(el: Element, kind: AssistantViewFieldKind): boolean {
  if (el.tagName === "INPUT") {
    const input = el as HTMLInputElement;
    if (kind === "check") return input.checked;
    if (kind === "file") return (input.files?.length ?? 0) > 0;
    return input.value !== "";
  }
  if (el.tagName === "TEXTAREA") return (el as HTMLTextAreaElement).value !== "";
  if (el.tagName === "SELECT") {
    const chosen = Array.from((el as HTMLSelectElement).selectedOptions);
    return chosen.some((option) => option.value !== "" && !isPrivate(option));
  }
  const checked = el.getAttribute("aria-checked");
  if (checked !== null) return checked === "true";
  const role = el.getAttribute("role");
  if (role === "radiogroup" || role === "listbox") {
    return Array.from(el.querySelectorAll(CHOSEN)).some((option) => !isPrivate(option));
  }
  const value = el.getAttribute("aria-valuetext") ?? el.getAttribute("aria-valuenow");
  if (value !== null) return value !== "";
  return written(el);
}

function disabledOf(el: Element): boolean {
  return (
    (el as HTMLButtonElement).disabled === true ||
    el.getAttribute("aria-disabled") === "true" ||
    el.closest("fieldset:disabled") !== null
  );
}

/** The error a field shows: what it names as its error, else its description while invalid. */
function errorOf(el: Element): string {
  if (el.getAttribute("aria-invalid") !== "true") return "";
  return byIds(el, "aria-errormessage") || byIds(el, "aria-describedby") || "Invalid";
}

const HEADING = /^H([1-6])$/;
/** What a person acts on inside a notice. */
const INTERACTIVE =
  'button, a[href], input, select, textarea, [role="button"], [role="link"], [role="checkbox"], [role="switch"], [role="combobox"]';
const NOTICE_ROLES = new Set(["status", "note", "log"]);
const LIST = 'ol, ul, [role="list"]';

/** The outline as it is built: its entries and whether any were left out. */
interface Builder {
  nodes: AssistantViewNode[];
  trimmed: boolean;
  /** Elements already outlined (a dialog), skipped where the walk meets them again. */
  done: Set<Element>;
}

function push(b: Builder, node: AssistantViewNode): void {
  if (b.nodes.length >= ASSISTANT_PAGE_VIEW_MAX_NODES) {
    b.trimmed = true;
    return;
  }
  const name = clip(node.name, ASSISTANT_PAGE_VIEW_NAME_MAX_RUNES);
  if (name === "" && node.role !== "field") return;
  const out: AssistantViewNode = { ...node, name };
  if (out.error !== undefined) out.error = clip(out.error, ASSISTANT_PAGE_VIEW_ERROR_MAX_RUNES);
  b.nodes.push(out);
}

/** Where an entry sits, `depth` named sections deep: no deeper than the engine takes. */
function sits(depth: number): { depth?: number } {
  return depth > 0 ? { depth: Math.min(depth, MAX_DEPTH) } : {};
}

/**
 * What marks the step a person is on in `list`, whose items are steps if
 * anything does. Only its own items are asked: a row of a list may draw a
 * stepper of its own, whose steps are not the list's.
 */
function stepMarks(list: Element): Element[] {
  return Array.from(list.querySelectorAll('[aria-current="step"]')).filter(
    (mark) => mark.closest(LIST) === list && reachable(mark),
  );
}

/** The entries for `list`, whose items are steps: the one holding any of `marks` is current. */
function steps(b: Builder, list: Element, marks: readonly Element[], depth: number): void {
  for (const item of Array.from(list.children)) {
    if (!shown(item) || item.hasAttribute(PRIVATE_ATTRIBUTE)) continue;
    const current = marks.some((mark) => item.contains(mark));
    push(b, {
      role: "step",
      name: textOf(item),
      ...sits(depth),
      ...(current ? { current } : {}),
    });
  }
}

/** The controls of a notice, whose words are said already. */
function controlsIn(notice: Element): Element[] {
  return Array.from(notice.querySelectorAll(INTERACTIVE)).filter(reachable);
}

/**
 * Outline `el` and what it holds, at `depth` named sections deep. A walk only
 * steps down, so it starts from what is [reachable] and asks each element for
 * its own mark.
 */
function walk(b: Builder, el: Element, depth: number): void {
  if (b.done.has(el) || !shown(el) || el.hasAttribute(PRIVATE_ATTRIBUTE)) return;
  if (el.tagName === "IFRAME") return;
  const role = el.getAttribute("role");
  const at = sits(depth);
  const heading = HEADING.exec(el.tagName);
  if (heading || role === "heading") {
    const level = Number(el.getAttribute("aria-level") ?? heading?.[1] ?? 2);
    push(b, { role: "heading", name: nameOf(el), level: Math.min(Math.max(level, 1), 6), ...at });
    return;
  }
  const kind = fieldKind(el);
  if (kind !== null) {
    const required =
      (el as HTMLInputElement).required || el.getAttribute("aria-required") === "true";
    const disabled = disabledOf(el);
    const error = errorOf(el);
    push(b, {
      role: "field",
      name: labelOf(el),
      field: kind,
      filled: filledOf(el, kind),
      ...(required ? { required } : {}),
      ...(disabled ? { disabled } : {}),
      ...(error ? { error } : {}),
      ...at,
    });
    return;
  }
  const button =
    el.tagName === "BUTTON" ||
    el.tagName === "SUMMARY" ||
    role === "button" ||
    (el.tagName === "INPUT" &&
      ["submit", "button", "reset"].includes((el as HTMLInputElement).type));
  if (role === "tab") {
    const current = el.getAttribute("aria-selected") === "true";
    push(b, { role: "tab", name: nameOf(el), ...(current ? { current } : {}), ...at });
    return;
  }
  if (button || role === "menuitem") {
    const name =
      el.tagName === "INPUT" ? ((el as HTMLInputElement).value ?? "") || nameOf(el) : nameOf(el);
    const disabled = disabledOf(el);
    push(b, { role: "button", name, ...(disabled ? { disabled } : {}), ...at });
    return;
  }
  if ((el.tagName === "A" && el.hasAttribute("href")) || role === "link") {
    const disabled = el.getAttribute("aria-disabled") === "true";
    push(b, { role: "link", name: nameOf(el), ...(disabled ? { disabled } : {}), ...at });
    return;
  }
  if (role === "alert" || role === "alertdialog") {
    push(b, { role: "alert", name: textOf(el), ...at });
    for (const control of controlsIn(el)) walk(b, control, depth);
    return;
  }
  // A NOTICE is a short status line or a callout; a long live region is a
  // region that updates, outlined like any other. Only a notice's words are
  // read: read at every container, each element's would be read again for
  // every container around it.
  const live = el.getAttribute("aria-live");
  const callout = el.classList.contains("crewlet-callout");
  if (callout || (role !== null && NOTICE_ROLES.has(role)) || (live !== null && live !== "off")) {
    const text = textOf(el);
    if (callout || [...text].length <= ASSISTANT_PAGE_VIEW_NAME_MAX_RUNES) {
      push(b, { role: "notice", name: text, ...at });
      for (const control of controlsIn(el)) walk(b, control, depth);
      return;
    }
  }
  const marks = el.matches(LIST) ? stepMarks(el) : [];
  // A NAMED REGION is a section of the outline, and what it holds sits one
  // deeper. So is a named list of steps, for several may follow each other.
  const legend = el.tagName === "FIELDSET" ? el.querySelector(":scope > legend") : null;
  const section =
    el.tagName === "SECTION" ||
    el.tagName === "FIELDSET" ||
    el.tagName === "FORM" ||
    role === "region" ||
    role === "group" ||
    role === "form" ||
    role === "tabpanel" ||
    marks.length > 0
      ? sectionName(el)
      : "";
  let inner = depth;
  if (section !== "") {
    push(b, { role: "section", name: section, ...at });
    inner = depth + 1;
  }
  if (marks.length > 0) {
    steps(b, el, marks, inner);
    return;
  }
  for (const child of Array.from(el.children)) {
    if (child === legend) continue;
    walk(b, child, inner);
  }
}

/** The dialogs open now, outside `skip` (the assistant's own panel). */
function openDialogs(doc: Document, skip: Element | null): Element[] {
  return Array.from(
    doc.querySelectorAll('dialog[open], [role="dialog"], [role="alertdialog"]'),
  ).filter((d) => reachable(d) && !(skip && skip.contains(d)));
}

/**
 * The outline of `main`, the screen's own pane, with any dialog open over it
 * first; `skip` is the assistant's own panel, never outlined. Held to the
 * outline's bounds, its entries past them left out and `trimmed` said.
 */
export function buildPageView(
  main: Element | null,
  skip: Element | null = null,
): AssistantPageView {
  const b: Builder = { nodes: [], trimmed: false, done: new Set() };
  const doc = main?.ownerDocument ?? (typeof document === "undefined" ? null : document);
  if (doc) {
    for (const dialog of openDialogs(doc, skip)) {
      push(b, { role: "dialog", name: nameOf(dialog) || "Dialog" });
      b.done.add(dialog);
      for (const child of Array.from(dialog.children)) walk(b, child, 1);
    }
  }
  if (main && reachable(main) && !(skip && skip.contains(main))) {
    for (const child of Array.from(main.children)) {
      if (skip && child.contains(skip)) continue;
      walk(b, child, 0);
    }
  }
  const view: AssistantPageView = { nodes: b.nodes };
  if (b.trimmed) view.trimmed = true;
  while (view.nodes.length > 0 && wireBytes(view) > ASSISTANT_PAGE_VIEW_MAX_BYTES) {
    view.nodes.pop();
    view.trimmed = true;
  }
  return view;
}

/**
 * `context` with an outline of the screen as it is drawn now ([buildPageView]),
 * read when a question or a report is sent rather than on every publish,
 * since the drawn page moves without the registry hearing. The outline is
 * shed from its end, and marked `trimmed`, where the whole would not fit.
 */
export function withView(context: AssistantPageContext): AssistantPageContext {
  if (typeof document === "undefined") return context;
  const view = buildPageView(
    document.getElementById(SCREEN_SCROLL_ID),
    document.querySelector(".crewlet-app-shell__aside"),
  );
  const out: AssistantPageContext = { ...context, view };
  while (!pageContextFits(out) && view.nodes.length > 0) {
    view.nodes.pop();
    view.trimmed = true;
  }
  return pageContextFits(out) ? out : context;
}
