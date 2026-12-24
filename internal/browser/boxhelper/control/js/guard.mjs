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
// until its document goes (documentKey) or, that unread, until Playwright tells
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
// PAUSE_MS is how long a round waits for frames whose answers the finding may
// do without (settled): a frame that lives answers between two of its tasks,
// and past a tenth of a second a person sees their typing lag. It decides
// nothing: a frame that may have the focus is waited for however long it
// takes.
const PAUSE_MS = 100
// CLASSES are the classes of a finding, each letting less in than the last.
const CLASSES = ["safe", "unknown", "sensitive"]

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
// word its first most characters, its labels' together; whether it is the one
// a document names where nothing in it is focused, its body (rest); and
// whether that document says it has the focus (has), itself or in a frame
// within, and the element that it is the one focused (focused).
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
    rest: this === document.body || this === document.documentElement,
    has: document.hasFocus(),
    focused: this.matches(":focus"),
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

// SILENT is what frameSession answers for a frame that has yet to answer.
const SILENT = Symbol("silent")

// Unsettled is a check that could not ask a frame of the page that may have the
// focus, so it cannot say where a key would go: none goes on it, nor does a
// person's word let one.
class Unsettled extends Error {}

// Guard is one supervisor's guard. pages is the live view's registry, whose
// boot field ids run in and which draws a new one once they run out; bounds
// is launch.json's control.
export class Guard {
  constructor({ clock, pages, log, bounds }) {
    this.clock = clock
    this.pages = pages
    this.log = log
    this.bounds = bounds
    // worlds are the guard's world of each frame a session shows, by
    // session, {loader, context} by frame id, kept while the frame keeps
    // its document; frames are a page's frames in another process, {session,
    // tree, has, names, asking} by frame, kept while the frame lives: its tree
    // and where it said its focus was (focused), as last answered, and the
    // question it has yet to answer. latest is the last check of each page,
    // past which an earlier one stops, and last what its last finding was come
    // to by, {ways, past} (focus), and hold as it was.
    this.worlds = new WeakMap()
    this.frames = new WeakMap()
    this.latest = new WeakMap()
    this.last = new WeakMap()
    // owed is what each page's frames owe an answer for (owing), hold the holds
    // that ended.
    this.owed = new WeakMap()
    this.hold = 0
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
    this.groups = 0
  }

  // check is the field focused on record's page: {class, named, typed,
  // inserts, picker}, the picker indicator where the focus inside a segmented
  // input is on it, as field an unknown one's id (f) or, for a safe focus
  // that takes keys alone (keysOnly), its document's (p), and with copy what
  // a copy reads there (selected), at most copy code points, as copied {text,
  // cut} or {sensitive: true}, unless the field is sensitive. A descent that
  // fails is tried once more on fresh worlds and sessions, then is unknown,
  // logged without a word of the page, or, Unsettled, throws. One a later
  // check overtook answers nothing.
  async check(record, { copy } = {}) {
    if (record.session === undefined) return this.unknown(record, pageKey(record))
    const turn = ++this.checks
    this.latest.set(record, turn)
    for (let attempt = 1; ; attempt++) {
      const at = { key: pageKey(record), turn }
      try {
        return (await this.near(record, copy, at)) ?? (await this.settled(record, copy, at))
      } catch (err) {
        if (this.latest.get(record) !== turn) return undefined
        this.forget(record)
        if (attempt > 1) {
          this.log("guard_failed", { error: describe(err) })
          if (err instanceof Unsettled) throw err
          return this.unknown(record, at.key)
        }
      }
    }
  }

  // ended says a hold ended, after which the model's calls may have moved the
  // focus of any page, unknown to the guard but for a Tab (tabbed). A check
  // still under way stops.
  ended() {
    this.hold++
    this.latest = new WeakMap()
  }

  // left says the answer of record's check under way is waited for no longer:
  // it stops, so it does nothing more to a page the person may have left.
  left(record) {
    this.latest.delete(record)
  }

  // tabbed says a Tab is sent record's page, a person's, or the model's, told
  // before its call is handed on, and answers what over takes it by.
  tabbed(record) {
    const tab = { document: undefined }
    this.owed.set(record, { ...this.owing(record), tab })
    return tab
  }

  // crossed says a call of the model's is handed on that may move the focus of
  // record's page: an element that has it then no longer says that a Tab on its
  // way came to rest, as past a press (released).
  crossed(record) {
    const owed = this.owing(record)
    if (owed.tab !== false) this.owed.set(record, { ...owed, crossed: true })
  }

  // over says the model's call that sent record's page tab was answered, or the
  // hold it was sent under ended, so its keys were sent: the Tab came to rest, or
  // is owed for while the page keeps the document it was sent (gone).
  async over(record, tab) {
    await this.sent(record, tab)
    if (this.owing(record).tab === tab && this.moving(record)) await this.resting(record)
  }

  // leaving says a person takes record's page to another document, tab their last
  // Tab there, or undefined: the page is asked what it shows before it goes, and
  // left all the same where it does not say within PAUSE_MS.
  async leaving(record, tab) {
    if (tab !== undefined) await this.paused(this.sent(record, tab).catch(() => {}))
  }

  // sent reads the document record's page shows once tab's keys were sent, the one
  // that was sent them or a later one. The first read stands: a hold's end after
  // the page was left would read the next document's.
  async sent(record, tab) {
    if (record.session === undefined || this.owing(record).tab !== tab) return
    const tree = await frameTree(record.session)
    tab.document ??= tree.loaders.get(tree.root)
  }

  // gone forgets a Tab once record's page shows a later document than sent read,
  // whose frames were sent none.
  async gone(record) {
    const owed = this.owing(record)
    if (owed.tab.document === undefined) return
    const tree = await frameTree(record.session)
    if (tree.loaders.get(tree.root) !== owed.tab.document) this.answered(record, owed, { tab: false, crossed: false })
  }

  // moving is whether a Tab sent record's page may be on its way still, no press
  // sent since (resting).
  moving(record) {
    const owed = this.owing(record)
    return owed.tab !== false && !owed.crossed && record.session !== undefined
  }

  // resting looks, before a press is sent record's page, or as over says, whether
  // a Tab on its way (moving) came to rest: an element the press then puts the
  // focus on would not say so. It decides nothing where that is not read within
  // PAUSE_MS.
  async resting(record) {
    const owed = this.owing(record)
    const page = async () => ({ session: record.session, tree: await frameTree(record.session) })
    const descent = async () => this.descend(record, {}, await page(), { passed: new Set() })
    const way = await this.paused(descent().catch(() => undefined))
    if (way?.sure) this.answered(record, owed, { tab: false })
  }

  // pressed says a press is sent record's page, landing in the frame on
  // (hit.mjs), or undefined where that was not read. On the page's own content
  // it has the focus there, wherever the model's calls left it; in a frame,
  // once the frame says so (near).
  pressed(record, on) {
    const own = on === record.page.mainFrame()
    const { hold } = this
    this.owed.set(record, { ...this.owing(record), ...(own ? { hold } : { entered: { frame: on, hold } }) })
    this.released(record, on)
  }

  // released says a release is sent record's page, landing as pressed says: the
  // browser sends it where it lands, not where its press did.
  released(record, on) {
    const owed = this.owing(record)
    const frames = new Set(owed.frames)
    if (on !== undefined && on !== record.page.mainFrame()) frames.add(on)
    this.owed.set(record, { ...owed, every: owed.every || on === undefined, frames, crossed: owed.tab !== false })
  }

  // owing is what was sent record's page that its frames in other processes may
  // yet turn into a move of the focus the page does not know of, each settled
  // by an answer given since: hold, the holds that had ended as every frame last
  // answered or a press gave the focus to what it landed on; entered, {frame,
  // hold}, the last press off the page's own content, where and in which hold;
  // every, one whose frame was not read; frames, those one landed in, a release
  // alike; tab, a Tab, every frame's until it came to rest (settled), with the
  // document over read, or false; and crossed, a press, or a call of the model's,
  // sent before that was known. A move the page's own process begins it knows of
  // as it answers.
  owing(record) {
    let owed = this.owed.get(record)
    if (owed === undefined) {
      owed = { hold: undefined, entered: undefined, every: false, frames: new Set(), tab: false, crossed: false }
      this.owed.set(record, owed)
    }
    return owed
  }

  // answered is what record's frames owe once change of owed is settled, or
  // undefined, nothing settled, where more was sent since owed was read.
  answered(record, owed, change) {
    if (this.owed.get(record) !== owed) return undefined
    const left = { ...owed, ...change }
    this.owed.set(record, left)
    return left
  }

  // near is the finding with no frame asked but those a press landed in and
  // those the page's own way to the focus leads through: where that ends at an
  // element with the focus, the page's or a frame's; or, nothing sent that a
  // frame owes an answer for, where all that the last finding was come to by
  // says what it said. Undefined where every frame is to be asked (settled): as
  // a hold begins, unless the person's last press landed in a frame and gave an
  // element drawn there the focus.
  async near(record, copy, at) {
    await this.gone(record)
    let owed = this.owing(record)
    const { hold } = this
    const began = owed.hold !== hold
    const entered = owed.entered?.hold === hold ? owed.entered.frame : undefined
    if ((began && entered === undefined) || owed.every || owed.crossed) return undefined
    const kept = this.framesOf(record)
    const frames = record.page.frames()
    const pressed = [...owed.frames].filter((frame) => frames.includes(frame))
    await Promise.all(pressed.map((frame) => this.ask(record, kept, frame, true)))
    if (this.latest.get(record) !== at.turn) return undefined
    owed = this.answered(record, owed, { frames: new Set() })
    if (owed === undefined) return undefined
    const tree = await frameTree(record.session)
    const passed = new Set()
    const first = await this.descend(record, at, { session: record.session, tree }, { copy, passed })
    if (this.latest.get(record) !== at.turn || first === undefined) return undefined
    if (began && !(first.sure && kept.get(entered)?.tree.loaders.has([...passed].at(-1)))) return undefined
    const ways = [first]
    if (first.sure) {
      this.answered(record, owed, { hold, tab: false })
    } else {
      const last = this.last.get(record)
      if (owed.tab || pressed.length > 0 || last?.hold !== hold || !same(first, last.ways[0])) return undefined
      for (const was of last.ways.slice(1)) {
        const f = kept.get(was.frame)
        if (f === undefined || !(await this.ask(record, kept, was.frame, true))) return undefined
        const now = await this.descend(record, at, f, { copy, passed: new Set() })
        if (now === undefined || !same(now, was)) return undefined
        ways.push({ ...now, frame: was.frame })
      }
    }
    if (this.latest.get(record) !== at.turn) return undefined
    this.last.set(record, { ways, past: first.past, hold })
    return judged(ways).found
  }

  // settled is the finding once the browser has settled where the focus of
  // record's page is. It hears of a focus crossing into another process from
  // the processes themselves, whose messages and answers to DevTools keep
  // their order (Chromium's channel-associated interfaces, both pins), so the
  // page is asked, then its frames in other processes, then the page again:
  // each answer comes after the word sent before it. A silent frame is done
  // without where another document has the focus and nothing is owed.
  //
  // A Tab came to rest once an element has the focus, or the page says
  // it lost it, the Tab having run off its end: on its way the page still has
  // it, or names the frame it left (both pins), unless it had lost it before
  // (adrift). One the page kept for itself looks like one on its way, so that is
  // given up past as many rounds as it has frames to pass (crossings).
  //
  // Where no document has the focus the browser took it from its window, and
  // the next key would give it back, perhaps to a frame that names a field still
  // (both pins): the page is brought to the front, which gives it back before
  // the key, or else given it itself, and asked again after each. Where still
  // none does, what the documents name is judged (judged).
  async settled(record, copy, at) {
    const adrift = this.last.get(record)?.past === true
    let wait = false
    let fronted = false
    let given = false
    let rested = false
    for (let rounds = 0, most = 1; ; ) {
      const owed = this.owing(record)
      const { hold } = this
      const tree = await frameTree(record.session)
      const silent = await this.round(record, tree, wait)
      if (silent.size === 0) rounds++
      most = Math.max(most, crossings(this.framesOf(record)))
      const focus = await this.focus(record, copy, at, tree, silent, fronted)
      if (this.latest.get(record) !== at.turn) return undefined
      rested ||= !owed.crossed && (focus?.sure === true || (focus?.past === true && !adrift))
      const moving = owed.tab !== false && !rested
      const owes = moving || owed.every || owed.hold !== hold || (fronted && !focus?.has)
      if (focus === undefined || (silent.size > 0 && owes)) {
        wait = true
      } else if (moving && rounds < most) {
        rounds += await this.drained(record, tree, most - rounds - 1, !owed.crossed, adrift)
      } else if (!focus.has && !fronted) {
        fronted = true
        await record.page.bringToFront()
      } else if (!focus.has && !given) {
        given = true
        const contextId = await this.world(record.session, tree, tree.root)
        await send(record.session, "Runtime.evaluate", { expression: "window.focus()", contextId })
      } else {
        const all = { hold, every: false, frames: new Set() }
        this.answered(record, owed, { ...(silent.size === 0 ? all : {}), tab: false, crossed: false })
        this.last.set(record, { ...focus, hold })
        return focus.found
      }
    }
  }

  // drained has the page, then every frame of it in another process, say whether
  // it has the focus (focused), most times over at most, so a Tab passes a frame
  // a round (settled) at less than a finding costs, and answers how often. With
  // early it stops once a Tab came to rest, or a frame fails, which is asked
  // anew after.
  async drained(record, tree, most, early, adrift) {
    const said = async (session, frames) => focused(session, await this.world(session, frames, frames.root))
    const frames = [...this.framesOf(record).values()].filter((f) => f.session !== undefined && f.tree !== undefined)
    for (let i = 0; i < most; i++) {
      const page = await said(record.session, tree)
      const answers = await Promise.all(frames.map((f) => said(f.session, f.tree).catch(() => undefined)))
      const lost = !page.has && !page.names && !adrift
      if (early && (lost || [page, ...answers].some((a) => a === undefined || a.sure))) return i + 1
    }
    return Math.max(most, 0)
  }

  // focus is where the focus of record's page is, {found, ways, has, sure,
  // past}: the finding of the ways descended (judged), whether a document has
  // the focus then, and an element of it, and whether the page itself said it
  // lost it, naming nothing. The page names the way down, and each frame says
  // for itself whether it has the focus (FOCUSED), since the page may never
  // hear: a Tab that runs off its end can drop the frame it was in without
  // telling the browser, which then tells the page nothing once the next Tab
  // goes back in there (both pins). A frame that has it off the page's way is
  // descended too; and lost, none having it, so is each that names an element
  // still. Undefined where a frame on the way is silent.
  async focus(record, copy, at, tree, silent, lost) {
    const passed = new Set()
    const first = await this.descend(record, at, { session: record.session, tree }, { copy, silent, passed })
    if (first === undefined) return undefined
    const ways = [first]
    const others = async (had) => {
      for (const [frame, f] of this.framesOf(record)) {
        if (silent.has(frame) || f.has !== had || !(had || f.names) || passed.has(f.tree.root)) continue
        const other = await this.descend(record, at, f, { copy, silent, passed })
        if (other === undefined) return false
        ways.push({ ...other, frame })
      }
      return true
    }
    if (!(await others(true))) return undefined
    if (lost && !ways.some((way) => way.has) && !(await others(false))) return undefined
    const { found, has, sure } = judged(ways)
    return { found, ways, has, sure, past: first.past }
  }

  // round asks every frame of record's page drawn in another process where the
  // focus is (ask), and answers which are silent: they have yet to answer, or
  // answered an error. With wait it waits for every one, and throws an error.
  // tree is the page's own frames; no session is tried for a frame the page or a
  // frame that answered shows, being drawn there.
  async round(record, tree, wait) {
    const kept = this.framesOf(record)
    const main = record.page.mainFrame()
    const frames = record.page.frames().filter((frame) => frame !== main)
    for (const [frame, f] of kept) {
      if (frames.includes(frame)) continue
      kept.delete(frame)
      f.session?.detach().catch(() => {})
    }
    const silent = new Set()
    let failed
    const all = async (some) => {
      if (some.length === 0) return
      const asked = some.map(async (frame) => {
        silent.add(frame)
        try {
          if (await this.ask(record, kept, frame, wait)) silent.delete(frame)
        } catch (err) {
          failed ??= err
        }
      })
      await this.paused(Promise.all(asked), wait)
      if (wait && failed !== undefined) throw failed
    }
    await all(frames.filter((frame) => kept.has(frame)))
    const shown = new Set(tree.loaders.keys())
    for (const [frame, f] of kept) if (!silent.has(frame)) for (const id of f.tree.loaders.keys()) shown.add(id)
    if (shown.size !== frames.length + 1) await all(frames.filter((frame) => !kept.has(frame)))
    return new Set(silent)
  }

  // framesOf are the frames kept of record's page.
  framesOf(record) {
    if (!this.frames.has(record)) this.frames.set(record, new Map())
    return this.frames.get(record)
  }

  // paused answers as p does, or nothing PAUSE_MS on unless wait.
  async paused(p, wait) {
    if (wait) return p
    let timer
    const past = new Promise((resolve) => {
      timer = this.clock.setTimeout(resolve, PAUSE_MS)
    })
    const said = await Promise.race([p, past])
    this.clock.clearTimeout(timer)
    return said
  }

  // ask has record's frame say where the focus is (say), kept in kept, and
  // answers whether it did. While it has yet to answer an earlier question it
  // is asked nothing more, so a frame that hangs is waited for once: it is
  // silent, or, with wait, asked anew once it answered, since that answer may
  // be older than the page's. One it cannot ask is Unsettled.
  async ask(record, kept, frame, wait) {
    for (let before = kept.get(frame)?.asking; before !== undefined; before = kept.get(frame)?.asking) {
      if (!wait) return false
      await before.catch(() => {})
    }
    const f = kept.get(frame) ?? {}
    kept.set(frame, f)
    f.asking = this.say(record, kept, frame, f)
    try {
      await f.asking
      return true
    } catch (err) {
      throw new Unsettled(`a frame did not say whether it has the focus: ${describe(err)}`)
    } finally {
      f.asking = undefined
    }
  }

  // say reads the tree of record's frame and where its focus is into f (focused),
  // on a session of its own, opened the first time, or drops it from kept
  // where it is drawn in its parent's process, which has none: a session shows
  // its frames. A frame's session ends as it goes, or goes on to another
  // process, before Playwright hears which, and between two it has none either
  // (SHARED), so once one fails the page is asked, whose answer comes after that
  // word: a frame gone is dropped, and one still there asked again on a session
  // anew.
  async say(record, kept, frame, f) {
    for (let attempt = 1; ; attempt++) {
      try {
        f.session ??= await record.page.context().newCDPSession(frame)
        if (this.frames.get(record) !== kept) throw new Error("the page was forgotten meanwhile")
        const known = this.worlds.get(f.session)?.get(f.tree?.root)?.context
        const said = known === undefined ? undefined : focused(f.session, known).catch(() => undefined)
        const tree = await frameTree(f.session)
        const context = await this.world(f.session, tree, tree.root)
        const answer = context === known ? await said : undefined
        Object.assign(f, answer ?? (await focused(f.session, context)), { tree })
        return
      } catch (err) {
        f.session?.detach().catch(() => {})
        f.session = undefined
        await frameTree(record.session)
        const shared = attempt > 1 && describe(err).includes(SHARED)
        if (shared || frame.isDetached()) {
          f.has = false
          return void kept.delete(frame)
        }
        if (attempt > 1) throw err
      }
    }
  }

  // descend follows the focus of record's page from a document, from's {session,
  // tree}, to the field and classifies it, each element described at depth 0,
  // which names its shadow roots and its frame, the deepest element reached
  // kept in at, every object it holds in one group released after: {found, key,
  // has, sure, past}: the finding, its element's key or a document's with
  // nothing focused, its body or no element named, and whether the document it
  // ends in has the focus: sure where an element of it says so, its word else,
  // which it gives of a frame within too; past, that from's own names nothing
  // and says it lost it. passed gathers the frames on the way, copy is check's.
  // A frame silent names ends it undefined; without silent each frame on the
  // way is asked alone (near).
  async descend(record, at, from, { copy, silent, passed }) {
    const group = `crewlet-guard-${++this.groups}`
    const touched = new Set()
    // lost is whether the document in frameId, naming nothing, says the page
    // lost the focus.
    const lost = (frameId, has) => !has && frameId === from.tree.root
    try {
      let { session, tree } = from
      touched.add(session)
      let frameId = tree.root
      let context = await this.world(session, tree, frameId)
      let object = await evaluate(session, context, group)
      let frames = 0
      let roots = 0
      for (;;) {
        passed.add(frameId)
        if (object === undefined) {
          const key = await documentKey(session, tree, frameId, context, group)
          const found = { class: "safe", named: false, typed: false, inserts: false, picker: "" }
          const { has } = await focused(session, context)
          found.field = this.idOf(key, "p")
          return { found, key, has, sure: false, past: lost(frameId, has) }
        }
        const { node } = await send(session, "DOM.describeNode", { objectId: object.objectId, depth: 0 })
        const key = nodeKey(tree, frameId, node)
        at.key = key
        // unread is a field past which the guard cannot go, whose document's
        // word on the focus is all there is.
        const unread = async () => {
          const { has } = await focused(session, context)
          return { found: this.unknown(record, key), key, has, sure: false, past: false }
        }
        const closed = node.shadowRoots?.find((r) => r.shadowRootType === "closed")
        if (closed !== undefined) {
          if (++roots > this.bounds.guard_roots) return unread()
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
          if (++frames > this.bounds.guard_frames) return unread()
          if (!tree.loaders.has(node.frameId)) {
            const entered = await this.frameSession(record, node.frameId, silent)
            if (entered === SILENT) return undefined
            if (entered === undefined) return unread()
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
        if (keysOnly(found)) {
          found.field = this.idOf(await documentKey(session, tree, frameId, context, group), "p")
        }
        if (copy !== undefined && found.class !== "sensitive") {
          found.copied = await this.selected(session, context, object, copy, group)
        }
        const rest = facts.rest === true
        const inner = () => focusedIn(session, context, node, group, this.bounds.guard_roots)
        const on = facts.has && (facts.focused || (await inner()))
        const sure = on && !(rest && keysOnly(found))
        const has = sure || (facts.has && (rest || node.localName === "fencedframe"))
        return { found, key, has, sure, past: rest && keysOnly(found) && lost(frameId, has) }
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
  // another process, found by its tree's root as it answered; SILENT where a
  // silent frame may be it, which is no field a person's word lets a key into;
  // or undefined where none is it, all asked again for a frame that came since.
  // Without silent the frame alone is asked anew, SILENT where none was it, or
  // it says it does not have the focus.
  async frameSession(record, frameId, silent) {
    const kept = this.framesOf(record)
    const find = (past) => [...kept].find(([frame, f]) => !past.has(frame) && f.tree?.root === frameId)
    const known = find(silent ?? new Set())
    if (silent === undefined) {
      return known !== undefined && (await this.ask(record, kept, known[0], true)) && known[1].has ? known[1] : SILENT
    }
    if (known !== undefined) return known[1]
    if (silent.size > 0) return SILENT
    await this.round(record, await frameTree(record.session), true)
    return find(silent)?.[1]
  }

  // forget drops what the guard keeps of record's page, every frame's
  // session let go, so the next descent starts afresh.
  forget(record) {
    const kept = this.frames.get(record)
    this.frames.delete(record)
    for (const { session } of kept?.values() ?? []) session?.detach().catch(() => {})
    if (record.session !== undefined) this.worlds.delete(record.session)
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

// documentKey names the document frameId holds in tree, read in the guard's
// world context of it: by its own node, as an element of it is, which a
// navigation within it (its history, a fragment) keeps, the same script
// listening, as document.open does, and which a javascript: address replaces
// under the same loader, telling no one (both pins).
async function documentKey(session, tree, frameId, context, group) {
  const { objectId } = await evaluate(session, context, group, "document")
  const { node } = await send(session, "DOM.describeNode", { objectId, depth: 0 })
  return nodeKey(tree, frameId, node)
}

// crossings is how many rounds a Tab passes through every one of kept's frames
// in: one a frame, and one more for each inside another, which passes it back
// there.
function crossings(kept) {
  const inside = (frame) => {
    for (let up = frame.parentFrame(); up !== null; up = up.parentFrame()) if (kept.has(up)) return true
    return false
  }
  return kept.size + [...kept.keys()].filter(inside).length
}

// same is whether two descents of one document (descend) came to one end.
function same(a, b) {
  return a.key === b.key && a.has === b.has && a.sure === b.sure
}

// judged is the way of ways (descend) whose finding stands: of those that end
// at an element with the focus, else of those whose document has it, else of
// all, the one that lets least in; of one class the last, a frame's own word
// before the page's, but the first, the page's, where none has the focus, since
// the page hears the key then.
function judged(ways) {
  const by = [(way) => way.sure, (way) => way.has, () => true]
  const some = by.map((of) => ways.filter(of)).find((of) => of.length > 0)
  const strict = (way) => CLASSES.indexOf(way.found.class)
  return some.reduce((a, b) => (strict(b) > strict(a) || (strict(b) === strict(a) && b.has) ? b : a))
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

// focusedIn is whether an element that node's own user-agent shadow root draws,
// or such an element's own, at most most deep, is the one focused, where node
// itself does not say so (:focus, both pins): a date input's picker indicator, a
// media element's controls.
async function focusedIn(session, context, node, group, most) {
  for (let depth = 0; depth < most; depth++) {
    const root = node.shadowRoots?.find((r) => r.shadowRootType === "user-agent")
    if (root === undefined) return false
    const { object } = await send(session, "DOM.resolveNode", {
      backendNodeId: root.backendNodeId,
      executionContextId: context,
      objectGroup: group,
    })
    const inner = await element(session, object, "function () { return this.activeElement }", group)
    if (inner === undefined) return false
    if (await value(session, inner, `function () { return this.matches(":focus") }`, [], group)) return true
    node = (await send(session, "DOM.describeNode", { objectId: inner.objectId, depth: 0 })).node
  }
  return false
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

// FOCUSED answers whether a document has the focus, itself or in a frame
// within, whether it names an element of its own, not its body, which it names
// where nothing is focused, unless that is a field, and whether that element is
// the one focused.
export const FOCUSED = `(() => {
  const { activeElement: e, body, documentElement } = document
  const names = body?.isContentEditable === true || ![null, body, documentElement].includes(e)
  const has = document.hasFocus()
  return [has, names, has && names && e.matches(":focus")]
})()`

// focused is FOCUSED of the document of the guard's world context, {has,
// names, sure}.
async function focused(session, context) {
  const { result, exceptionDetails } = await send(session, "Runtime.evaluate", {
    expression: FOCUSED,
    contextId: context,
    returnByValue: true,
  })
  if (exceptionDetails !== undefined) throw new Error("the guard's own expression threw in the page")
  const [has, names, sure] = result.value
  return { has, names, sure }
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
