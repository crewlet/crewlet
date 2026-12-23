// guard.mjs: the field a person's typing would reach on a page, found and
// classified through the helper's own DevTools sessions, never in the page's
// world: from the page's focus down through the open shadow roots script
// sees, in an isolated world of the guard's own per frame and document, each
// closed root resolved into that world, and frames in and out of the page's
// process, at most control.guard_frames frames and control.guard_roots closed
// roots deep; the field sensitive, unknown or safe by facts the page cannot
// fake in that world. An unknown field takes an id of the boot (f), and so does
// the document of a safe focus that takes keys alone (p), whose own key
// listeners may draw a field the guard cannot read. A person's word on an id
// lets their typing in there for one hold, as long as the guard names it so:
// until its document goes (documentId) or, that unread, until Playwright tells
// the page that a frame navigated or went (unread).
// internal/browser/boxhelper/control's package doc carries the argument.

import { send } from "./cdp.mjs"
import { describe } from "./common.mjs"
import { ID_MAX } from "./pages.mjs"

// WORLD is the name of the guard's world in a frame, which DevTools keeps one
// of per frame, document and name.
const WORLD = "crewlet-guard"

// FACT_CHARS is how much of each word a page gives a field the guard reads,
// its labels' together: a name, an id or a label says what a field is for in
// its first words, and a thousand characters keep a page's long label from
// costing every check.
const FACT_CHARS = 1000

// FIELDS_KEPT is how many ids of unknown fields and documents the guard
// keeps, and how many of one hold's overrides: past the fields a person meets
// in any hold, so an id is dropped only by a page that makes a thousand
// others; one dropped takes a new id when it is focused again, which a person
// confirms again.
const FIELDS_KEPT = 1000

// SENSITIVE_WORDS are the words that name a field a password, a code or card
// details: those the autofill and password-manager heuristics browsers ship
// match, each matched as whole words in any case, a phrase also as the one
// word a name or an id runs it into (cardnumber). A closed list: each word
// more refuses typing into every field it names.
export const SENSITIVE_WORDS = Object.freeze([
  "password",
  "passcode",
  "passphrase",
  "passwd",
  "pwd",
  "pin",
  "otp",
  "one time",
  "onetimecode",
  "2fa",
  "mfa",
  "totp",
  "verification code",
  "verificationcode",
  "security code",
  "securitycode",
  "cvv",
  "cvc",
  "csc",
  "card number",
  "cardnumber",
  "cc number",
  "ccnumber",
  "cc num",
  "ccnum",
  "credit card",
  "creditcard",
])

// SENSITIVE_TOKENS are the autocomplete tokens of a credential and of card
// details, as HTML defines them, which a page sets for the browser's own
// autofill and may name a field by.
export const SENSITIVE_TOKENS = Object.freeze([
  "current-password",
  "new-password",
  "one-time-code",
  "cc-number",
  "cc-csc",
  "cc-exp",
  "cc-exp-month",
  "cc-exp-year",
])

// TEXT_TYPES are the input types a person types words into, SEGMENTED those
// whose segments take typed digits as keys alone (insertText fills none,
// measured on both pins), ROLES the roles of a field a script draws, any of
// an element's roles read as its own, since a browser takes the first it
// knows, and OPAQUE the elements whose content the guard reads no DOM of:
// what a script draws or a plugin shows, and a frame the descent did not
// enter, a fenced frame's always, DevTools naming no frame of it on the
// page's side.
// INDICATOR is the pseudo-element a segmented input's user-agent shadow root
// draws its picker's indicator as, which DevTools names.
const TEXT_TYPES = new Set(["text", "search", "url", "tel", "email", "password", "number"])
const SEGMENTED = new Set(["date", "time", "datetime-local", "month", "week"])
const ROLES = new Set(["textbox", "searchbox", "combobox"])
const OPAQUE = new Set(["canvas", "embed", "object", "iframe", "frame", "fencedframe"])
// OWNERS are the elements whose frame the descent enters: DevTools gives a
// document's element its own frame's id too, which names no frame within.
const OWNERS = new Set(["iframe", "frame", "object", "embed"])
// ENDINGS are what Playwright tells a page once a document of it may have
// ended: a frame of it navigated, or was taken away, which no navigation
// tells (both pins).
const ENDINGS = Object.freeze(["framenavigated", "framedetached"])
const INDICATOR = "-webkit-calendar-picker-indicator"
// SHARED is how Playwright says a frame has no session of its own, being
// drawn in its parent's process; any other failure to open one is a frame the
// guard could not ask (Unsettled).
const SHARED = "it is a part of the parent frame's session"

// FOLLOW answers the element focused under from, a document or a shadow root,
// through the open shadow roots script sees, or null.
const FOLLOW = `(from) => {
  let e = from.activeElement
  while (e !== null && e.shadowRoot !== null && e.shadowRoot.activeElement !== null) e = e.shadowRoot.activeElement
  return e
}`
const TOP = `(${FOLLOW})(document)`
const IN_ROOT = `function () { return (${FOLLOW})(this) }`

// FACTS answers what the element says of itself in the guard's world, each
// word its first most characters, its labels' together.
const FACTS = `function (most) {
  const cut = (s) => (typeof s === "string" ? s.slice(0, most) : "")
  const native = this instanceof HTMLInputElement ? "input" : this instanceof HTMLTextAreaElement ? "textarea" : ""
  let label = ""
  const add = (l) => { if (l !== null && label.length < most) label = (label + " " + l.textContent).slice(0, most) }
  for (const l of this.labels ?? []) add(l)
  const root = this.getRootNode()
  for (const id of (this.getAttribute("aria-labelledby") ?? "").split(/\\s+/)) {
    if (id !== "" && typeof root.getElementById === "function") add(root.getElementById(id))
  }
  const inside = (r) => r !== null && r !== undefined && r.querySelector("input, textarea") !== null
  return {
    tag: this.localName,
    native,
    type: native === "input" ? this.type : "",
    readonly: native === "input" && this.readOnly,
    autocomplete: cut(this.getAttribute("autocomplete")),
    name: cut(this.getAttribute("name")),
    id: cut(this.id),
    aria_label: cut(this.getAttribute("aria-label")),
    placeholder: cut(this.getAttribute("placeholder")),
    label,
    security: getComputedStyle(this).getPropertyValue("-webkit-text-security"),
    editable: this.isContentEditable === true,
    role: cut(this.getAttribute("role")),
    inside: inside(this) || inside(this.shadowRoot),
    popup: this instanceof HTMLSelectElement && !this.multiple && this.size <= 1,
  }
}`

// SELECTED answers the text selected in the element, a text field's own
// between its selection's ends, null where it holds none, or, with doc, its
// document's: well formed, its C0 and C1 controls and DEL stripped but the
// line feed and the tab, its first chars code points, and whether more
// followed.
const SELECTED = `function (chars, doc) {
  let text
  if (doc) {
    text = String(this.ownerDocument.getSelection() ?? "")
  } else {
    const field = this instanceof HTMLInputElement || this instanceof HTMLTextAreaElement
    const start = field ? this.selectionStart : null
    if (typeof start !== "number" || start === this.selectionEnd) return null
    text = this.value.slice(start, this.selectionEnd)
  }
  const points = []
  for (const p of text.toWellFormed().replace(/[\\u0000-\\u0008\\u000b-\\u001f\\u007f-\\u009f]/gu, "")) {
    if (points.length === chars) return { text: points.join(""), cut: true }
    points.push(p)
  }
  return { text: points.join(""), cut: false }
}`

// HELD answers the element the selection under from, a document or a shadow
// root, lies inside, through the open shadow roots script sees: a text field
// it was left in or a closed root's host, which show it as a selection
// collapsed at that element whose text is not empty (measured on both pins);
// null where it lies in a document's or root's own nodes, or is empty.
const HELD = `(from) => {
  let scope = from
  for (;;) {
    const s = scope.getSelection()
    if (s === null || s.rangeCount === 0 || String(s) === "") return null
    const r = s.getRangeAt(0)
    if (!r.collapsed) return null
    const e = r.startContainer.childNodes[r.startOffset]
    if (e.shadowRoot === null) return e
    scope = e.shadowRoot
  }
}`
const HELD_TOP = `function () { return (${HELD})(this.ownerDocument) }`
const HELD_IN = `function () { return (${HELD})(this) }`

// INNER answers the pseudo-element a user-agent shadow root has focused.
const INNER = `function () { return this.activeElement?.getAttribute("pseudo") ?? "" }`

// classify is the class of a field by what it says of itself in its frame's
// world (FACTS): sensitive, unknown or safe; whether it names itself as
// SENSITIVE_WORDS say (named), which refuses the person's text there; whether
// its segments take typed digits as keys alone; whether it takes inserted
// text, as a text field, an editable element and a fenced frame do, where on
// anything else the browser would commit it at the frame's selection, which
// the focus may have left in another field (both pins); and the picker its
// keys open that the screen does not show, calendar for a writable segmented
// input's (a read-only one's open none, both pins), colour for a colour
// input's, menu for a select's popup, or "". Only an entry its name makes
// sensitive: a control naming one (a "Show password" button) takes keys.
export function classify(facts) {
  const f = facts !== null && typeof facts === "object" ? facts : {}
  const native = text(f.native)
  const type = text(f.type).toLowerCase()
  const tag = text(f.tag).toLowerCase()
  const scripted = text(f.role).toLowerCase().split(/\s+/).some((r) => ROLES.has(r))
  const security = text(f.security).trim().toLowerCase()
  const field = native === "textarea" || (native === "input" && TEXT_TYPES.has(type))
  const entry = field || f.editable === true || scripted
  const typed = native === "input" && SEGMENTED.has(type)
  const inserts = field || f.editable === true || tag === "fencedframe"
  const colour = native === "input" && type === "color"
  const picker = typed && f.readonly !== true ? "calendar" : colour ? "colour" : f.popup === true ? "menu" : ""
  const tokens = text(f.autocomplete).toLowerCase().split(/\s+/)
  const said = named(f)
  if (
    (native === "input" && type === "password") ||
    (security !== "" && security !== "none") ||
    tokens.some((t) => SENSITIVE_TOKENS.includes(t)) ||
    (entry && said)
  ) {
    return { class: "sensitive", named: said, typed, inserts, picker }
  }
  if (
    (f.editable === true && native === "") ||
    OPAQUE.has(tag) ||
    (scripted && !field) ||
    (tag.includes("-") && f.inside !== true)
  ) {
    return { class: "unknown", named: said, typed, inserts, picker }
  }
  return { class: "safe", named: said, typed, inserts, picker }
}

// LISTED is each of SENSITIVE_WORDS as the words it is matched as.
const LISTED = SENSITIVE_WORDS.map((w) => words(w))

// named is whether a field is named as SENSITIVE_WORDS says: its name, id or
// autocomplete split into words at digits and punctuation, and again at case
// changes too (cardNumber, but passWord whole), or its aria-label,
// placeholder or labels at all but letters and digits, holding one of the
// words as whole words; or its name or id is one of SENSITIVE_TOKENS.
function named(f) {
  const sources = [
    ...[f.name, f.id, f.autocomplete].flatMap((s) => [words(text(s)), words(camel(text(s)))]),
    ...[f.aria_label, f.placeholder, f.label].map((s) => words(text(s))),
  ]
  const token = [f.name, f.id].some((s) => SENSITIVE_TOKENS.includes(text(s).trim().toLowerCase()))
  return token || sources.some((said) => LISTED.some((w) => holds(said, w)))
}

// camel is s split where its case changes, as an identifier joins words:
// cardNumber, CVVCode.
function camel(s) {
  return s.replace(/(\p{Ll})(\p{Lu})/gu, "$1 $2").replace(/(\p{Lu})(\p{Lu}\p{Ll})/gu, "$1 $2")
}

// words is s's words, each a run of letters or of digits, in lower case.
function words(s) {
  return s.toLowerCase().match(/\p{L}+|\p{N}+/gu) ?? []
}

// holds is whether said holds the words of w in a row.
function holds(said, w) {
  for (let i = 0; i + w.length <= said.length; i++) {
    if (w.every((word, j) => said[i + j] === word)) return true
  }
  return false
}

// text is v where it is a string, else empty.
function text(v) {
  return typeof v === "string" ? v : ""
}

// Unsettled is a check that could not ask every frame of the page drawn in
// another process, so it cannot say where the browser has the focus: no key
// goes on it, nor does a person's word let one.
class Unsettled extends Error {}

// Guard is one supervisor's guard. pages is the live view's registry, whose
// boot field ids run in and which draws a new one once they run out; bounds
// is launch.json's control.
export class Guard {
  constructor({ pages, log, bounds }) {
    this.pages = pages
    this.log = log
    this.bounds = bounds
    // worlds are the guard's world of each frame a session shows, by
    // session, {loader, context} by frame id, kept while the frame keeps
    // its document; frames are the sessions of a page's frames in another
    // process, {session, tree} by frame, kept while the frame lives, tree
    // the frame's as last asked. tabs counts what may have started a Tab
    // through a page (tabbed), and still is its count as a page's focus last
    // settled, by page.
    this.worlds = new WeakMap()
    this.frames = new WeakMap()
    this.tabs = 0
    this.still = new WeakMap()
    // ids are the ids of unknown fields and documents, by key, the last
    // FIELDS_KEPT used, numbered in boot; overrides the person's words, {job,
    // epoch, boot, ids}, of one hold; endings, by page, {count}, how many of
    // ENDINGS Playwright told it since the guard first named a field there
    // whose typing may reach a document it did not read.
    this.ids = new Map()
    this.endings = new WeakMap()
    this.next = 1
    this.boot = undefined
    this.overrides = undefined
    this.checks = 0
  }

  // check is the field focused on record's page: {class, named, typed,
  // inserts, picker}, the picker indicator where the focus inside a segmented
  // input is on it, as field an unknown one's id (f) or, for a safe focus
  // that takes keys alone (keysOnly), its document's (p), and with copy what
  // a copy reads there (selected), at most copy code points, as copied {text,
  // cut} or {sensitive: true}, unless the field is sensitive. A descent that
  // fails is tried once more on fresh worlds and sessions, then is unknown,
  // logged without a word of the page, or, Unsettled, throws.
  async check(record, { copy } = {}) {
    if (record.session === undefined) return this.unknown(record, pageKey(record))
    for (let attempt = 1; ; attempt++) {
      const at = { key: pageKey(record) }
      try {
        return await this.settled(record, copy, at)
      } catch (err) {
        this.forget(record)
        if (attempt > 1) {
          this.log("guard_failed", { error: describe(err) })
          if (err instanceof Unsettled) throw err
          return this.unknown(record, at.key)
        }
      }
    }
  }

  // settled is the descent's finding once the browser has settled where the
  // focus of record's page is. The browser hears of a focus crossing into
  // another process from the processes themselves, and each one's messages
  // and answers to DevTools keep their order (Chromium's channel-associated
  // interfaces, both pins), so the page is asked, then its frames in other
  // processes, then the page again, by the descent: each answer comes after
  // the word sent before it. Where no element is focused a Tab may still be
  // on its way: each frame lets its own focus go before it passes the Tab on,
  // one frame a round at the least, so after as many rounds as it has frames
  // to pass (round) none has it, and nothing is focused.
  async settled(record, copy, at) {
    const { tabs } = this
    let tree = await frameTree(record.session)
    let passes = await this.round(record)
    let found = await this.descend(record, copy, at, tree)
    if (at.none && passes > 1 && this.still.get(record) !== tabs) {
      for (let pass = 1; pass < passes; pass++) {
        tree = await frameTree(record.session)
        passes = Math.max(passes, await this.round(record))
      }
      found = await this.descend(record, copy, at, tree)
    }
    this.still.set(record, tabs)
    return found
  }

  // tabbed says a Tab may be on its way through a page: one a person sends,
  // or, at a hold's end, any the model sends until the next.
  tabbed() {
    this.tabs++
  }

  // round asks every frame of record's page drawn in another process for its
  // tree, kept for the descent, and answers in how many rounds a Tab passes
  // through them all: one a frame, and one more for each inside another, which
  // passes it back there. One that answers with an error is Unsettled, unless
  // it is gone; one that never does outlasts the caller's bound.
  async round(record) {
    let kept = this.frames.get(record)
    if (kept === undefined) this.frames.set(record, (kept = new Map()))
    const main = record.page.mainFrame()
    const frames = record.page.frames().filter((frame) => frame !== main)
    for (const [frame, { session }] of kept) {
      if (frames.includes(frame)) continue
      kept.delete(frame)
      session.detach().catch(() => {})
    }
    const asked = await Promise.allSettled(frames.map((frame) => this.ask(record, kept, frame)))
    const failed = asked.find((a) => a.status === "rejected")
    if (failed !== undefined) throw new Unsettled(`a frame did not say where the focus is: ${describe(failed.reason)}`)
    const inside = (frame) => {
      for (let up = frame.parentFrame(); up !== null; up = up.parentFrame()) if (kept.has(up)) return true
      return false
    }
    return kept.size + [...kept.keys()].filter(inside).length
  }

  // ask reads the tree of record's frame on a session of its own, opened the
  // first time and kept, or, for one drawn in its parent's process, which has
  // none, does nothing: a session shows its frames. A frame's session ends as
  // it goes, or goes on to another process, before Playwright hears which, so
  // once one fails the page is asked, whose answer comes after that word: a
  // frame gone is passed, and one still there asked again on a session anew.
  async ask(record, kept, frame) {
    for (let attempt = 1; ; attempt++) {
      try {
        if (!kept.has(frame)) kept.set(frame, { session: await record.page.context().newCDPSession(frame) })
        const f = kept.get(frame)
        f.tree = await frameTree(f.session)
        return
      } catch (err) {
        kept.get(frame)?.session.detach().catch(() => {})
        kept.delete(frame)
        if (describe(err).includes(SHARED)) return
        await frameTree(record.session)
        if (frame.isDetached()) return
        if (attempt > 1) throw err
      }
    }
  }

  // descend follows record's focus to the field and classifies it, tree the
  // page's own frames, each element described at depth 0, which names its
  // shadow roots and its frame, the deepest element reached kept in at, and
  // none there whether no element is focused where it ended, every object it
  // holds in one group released after.
  async descend(record, copy, at, tree) {
    const group = `crewlet-guard-${++this.checks}`
    const touched = new Set()
    try {
      let session = record.session
      touched.add(session)
      let frameId = tree.root
      let context = await this.world(session, tree, frameId)
      let object = await evaluate(session, context, group)
      let frames = 0
      let roots = 0
      for (;;) {
        at.none = object === undefined
        if (object === undefined) {
          const found = { class: "safe", named: false, typed: false, inserts: false, picker: "" }
          return { ...found, field: await this.documentId(session, tree, frameId, context, group) }
        }
        const { node } = await send(session, "DOM.describeNode", { objectId: object.objectId, depth: 0 })
        const key = nodeKey(tree, frameId, node)
        at.key = key
        const closed = node.shadowRoots?.find((r) => r.shadowRootType === "closed")
        if (closed !== undefined) {
          if (++roots > this.bounds.guard_roots) return this.unknown(record, key)
          const { object: root } = await send(session, "DOM.resolveNode", {
            backendNodeId: closed.backendNodeId,
            executionContextId: context,
            objectGroup: group,
          })
          const inner = await element(session, root, IN_ROOT, group)
          if (inner !== undefined) {
            object = inner
            continue
          }
        } else if (node.frameId !== undefined && OWNERS.has(node.localName)) {
          if (++frames > this.bounds.guard_frames) return this.unknown(record, key)
          if (!tree.loaders.has(node.frameId)) {
            const entered = await this.frameSession(record, node.frameId)
            if (entered === undefined) return this.unknown(record, key)
            session = entered.session
            touched.add(session)
            tree = entered.tree
          }
          frameId = node.frameId
          context = await this.world(session, tree, frameId)
          object = await evaluate(session, context, group)
          continue
        }
        const facts = await value(session, object, FACTS, [FACT_CHARS], group)
        const found = classify(facts)
        if (found.picker === "calendar" && (await onIndicator(session, context, node, group))) {
          found.picker = "indicator"
        }
        // The branch above takes an embed, object or frame that holds a
        // document, so only a fenced frame comes here holding one unread: a
        // PDF's plugin is an embed in its viewer's document, read by now.
        if (found.class === "unknown") {
          found.field = node.localName === "fencedframe" ? this.unread(record, key) : this.idOf(key)
        }
        if (keysOnly(found)) found.field = await this.documentId(session, tree, frameId, context, group)
        if (copy !== undefined && found.class !== "sensitive") {
          found.copied = await this.selected(session, context, object, copy, group)
        }
        return found
      }
    } finally {
      for (const session of touched) send(session, "Runtime.releaseObjectGroup", { objectGroup: group }).catch(() => {})
    }
  }

  // selected is what a copy reads at object, the focused element, in the
  // guard's world context: its own selection, else its document's, followed
  // to the element it lies inside (HELD), a closed root entered as the
  // descent enters one. A field the focus left keeps a selection the screen
  // no longer shows, so it is read only as that field would be:
  // {sensitive: true} where it is sensitive. Inside an element that is no
  // text field, or past control.guard_roots, it reads as nothing.
  async selected(session, context, object, chars, group) {
    const own = await value(session, object, SELECTED, [chars, false], group)
    if (own !== null) return own
    let held = await element(session, object, HELD_TOP, group)
    let roots = 0
    while (held !== undefined) {
      const { node } = await send(session, "DOM.describeNode", { objectId: held.objectId, depth: 0 })
      const closed = node.shadowRoots?.find((r) => r.shadowRootType === "closed")
      if (closed === undefined) {
        const facts = await value(session, held, FACTS, [FACT_CHARS], group)
        if (facts.native === "") return undefined
        if (classify(facts).class === "sensitive") return { sensitive: true }
        break
      }
      if (++roots > this.bounds.guard_roots) return undefined
      const { object: root } = await send(session, "DOM.resolveNode", {
        backendNodeId: closed.backendNodeId,
        executionContextId: context,
        objectGroup: group,
      })
      held = await element(session, root, HELD_IN, group)
    }
    return value(session, object, SELECTED, [chars, true], group)
  }

  // unknown is the finding of a field the guard could not read on record's
  // page, named as unread names key: past a bound or in a frame the descent
  // could not enter, the deepest element; where it failed twice, the deepest
  // it reached; on a page with no session, the page. It takes text as the
  // browser commits it, once a person's word names it.
  unknown(record, key) {
    const field = this.unread(record, key)
    return { class: "unknown", named: false, typed: false, inserts: true, picker: "", field }
  }

  // unread is the id of the field key names on record's page where its
  // typing may reach a document the guard did not read, whose end key cannot
  // tell: named anew each time Playwright tells the page that a document of
  // it may have ended (ENDINGS), whichever frame's, as the guard cannot tell
  // whose takes the typing, and at a navigation within a document too, told
  // alike, so a person's word on it ends there, early perhaps. Nothing tells
  // of a document its page's own script writes over in place, by a
  // javascript: address or document.open (both pins): a word outlasts it.
  unread(record, key) {
    let ended = this.endings.get(record.page)
    if (ended === undefined) {
      ended = { count: 0 }
      this.endings.set(record.page, ended)
      for (const told of ENDINGS) record.page.on(told, () => ended.count++)
    }
    return this.idOf(`${key} after ${ended.count}`)
  }

  // documentId is the id (p) of the document frameId holds in tree, read in
  // the guard's world context of it: named as an element of it is, by its own
  // node, which a navigation within it (its history, a fragment) keeps, the
  // same script listening, as document.open does, and which a javascript:
  // address replaces under the same loader, telling no one (both pins).
  async documentId(session, tree, frameId, context, group) {
    const { objectId } = await evaluate(session, context, group, "document")
    const { node } = await send(session, "DOM.describeNode", { objectId, depth: 0 })
    return this.idOf(nodeKey(tree, frameId, node), "p")
  }

  // world is the guard's world in frameId on session, made once per frame
  // and document: tree, the session's frames now, says which document each
  // holds, and a frame no longer there is forgotten.
  async world(session, tree, frameId) {
    let worlds = this.worlds.get(session)
    if (worlds === undefined) this.worlds.set(session, (worlds = new Map()))
    const loader = tree.loaders.get(frameId)
    const kept = worlds.get(frameId)
    if (kept?.loader === loader) return kept.context
    const { executionContextId } = await send(session, "Page.createIsolatedWorld", { frameId, worldName: WORLD })
    worlds.set(frameId, { loader, context: executionContextId })
    for (const id of worlds.keys()) if (!tree.loaders.has(id)) worlds.delete(id)
    return executionContextId
  }

  // frameSession is {session, tree} of record's frame frameId, drawn in
  // another process, found by its tree's root as last asked, or once all are
  // asked again, for a frame that came since.
  async frameSession(record, frameId) {
    const find = () => [...this.frames.get(record).values()].find((f) => f.tree?.root === frameId)
    const known = find()
    if (known !== undefined) return known
    await this.round(record)
    return find()
  }

  // forget drops what the guard keeps of record's page, every frame's
  // session let go, so the next descent starts afresh.
  forget(record) {
    const kept = this.frames.get(record)
    this.frames.delete(record)
    for (const { session } of kept?.values() ?? []) session.detach().catch(() => {})
    if (record.session !== undefined) this.worlds.delete(record.session)
    this.still.delete(record)
  }

  // idOf is the id of the field or document key names, letter (f a field's,
  // p a document's) and a number of the boot, the same each time it is
  // focused while kept in the boot; past ID_MAX the registry draws a new
  // boot, and in a new boot, whoever drew it, ids start again from 1, as
  // tabs' and dialogs' do.
  idOf(key, letter = "f") {
    if (this.boot !== this.pages.boot) this.restart()
    const kept = this.ids.get(key)
    if (kept !== undefined) {
      this.ids.delete(key)
      this.ids.set(key, kept)
      return kept
    }
    if (this.next > ID_MAX) {
      this.pages.renew()
      this.restart()
    }
    const id = `${letter}${this.next++}`
    this.ids.set(key, id)
    if (this.ids.size > FIELDS_KEPT) this.ids.delete(this.ids.keys().next().value)
    return id
  }

  // restart numbers the fields and documents again from 1, in the
  // registry's boot.
  restart() {
    this.boot = this.pages.boot
    this.next = 1
    this.ids.clear()
  }

  // confirm records a person's word on id, an unknown field's, a document's
  // or a prompt's dialog's, for the hold of job's epoch, in the boot it was
  // read in: the words of another hold or boot are forgotten.
  confirm(job, epoch, id) {
    if (!this.overridden(job, epoch)) this.overrides = { job, epoch, boot: this.pages.boot, ids: new Set() }
    const { ids } = this.overrides
    ids.delete(id)
    ids.add(id)
    if (ids.size > FIELDS_KEPT) ids.delete(ids.values().next().value)
  }

  // confirmed is whether a person's word let their typing into id for the
  // hold of job's epoch, in this boot.
  confirmed(job, epoch, id) {
    return this.overridden(job, epoch) && this.overrides.ids.has(id)
  }

  // overridden is whether the words kept are the hold's of job's epoch in
  // this boot.
  overridden(job, epoch) {
    const o = this.overrides
    return o?.job === job && o.epoch === epoch && o.boot === this.pages.boot
  }
}

// pageKey names record's page as a field, where the descent found no element
// of it.
function pageKey(record) {
  return `page ${record.targetId ?? record.id}`
}

// keysOnly is whether found is a safe focus that takes keys alone, neither
// inserted text nor a date's typed keys: a page's body, a button, a link, a
// select, a video. What a person types there reaches only the page's own key
// listeners, which may draw a field of their own the guard cannot read, so
// the focus is named by its document, the page's or a frame's.
function keysOnly(found) {
  return found.class === "safe" && !found.inserts && !found.typed
}

// nodeKey names node, an element of the document frameId holds in tree or that
// document itself: by its number beside the document's loader, since each
// process numbers its nodes from 1.
function nodeKey(tree, frameId, node) {
  return `${frameId} ${tree.loaders.get(frameId)} ${node.backendNodeId}`
}

// frameTree is session's frames: its root's id and each frame's document,
// its loader, by frame id.
async function frameTree(session) {
  const { frameTree: root } = await send(session, "Page.getFrameTree")
  const loaders = new Map()
  const walk = (t) => {
    loaders.set(t.frame.id, t.frame.loaderId)
    for (const child of t.childFrames ?? []) walk(child)
  }
  walk(root)
  return { root: root.frame.id, loaders }
}

// onIndicator is whether the focus inside node, a segmented input, is on its
// picker's indicator, which a Tab reaches: the element its user-agent shadow
// root, which DevTools names among its roots, has focused, read in the
// guard's world context.
async function onIndicator(session, context, node, group) {
  const root = node.shadowRoots?.find((r) => r.shadowRootType === "user-agent")
  if (root === undefined) return false
  const { object } = await send(session, "DOM.resolveNode", {
    backendNodeId: root.backendNodeId,
    executionContextId: context,
    objectGroup: group,
  })
  return (await value(session, object, INNER, [], group)) === INDICATOR
}

// evaluate is the node expression names in the guard's world context, the
// element focused unless told otherwise, held in group, or undefined.
async function evaluate(session, context, group, expression = TOP) {
  const { result, exceptionDetails } = await send(session, "Runtime.evaluate", {
    expression,
    contextId: context,
    objectGroup: group,
  })
  if (exceptionDetails !== undefined) throw new Error("the guard's own expression threw in the page")
  return result?.objectId === undefined ? undefined : result
}

// element is fn's element called on object, held in group, or undefined.
async function element(session, object, fn, group) {
  const { result, exceptionDetails } = await send(session, "Runtime.callFunctionOn", {
    functionDeclaration: fn,
    objectId: object.objectId,
    objectGroup: group,
  })
  if (exceptionDetails !== undefined) throw new Error("the guard's own function threw in the page")
  return result?.objectId === undefined ? undefined : result
}

// value is fn called on object with args, answered by value.
async function value(session, object, fn, args, group) {
  const { result, exceptionDetails } = await send(session, "Runtime.callFunctionOn", {
    functionDeclaration: fn,
    objectId: object.objectId,
    arguments: args.map((v) => ({ value: v })),
    returnByValue: true,
    objectGroup: group,
  })
  if (exceptionDetails !== undefined) throw new Error("the guard's own function threw in the page")
  return result.value
}
