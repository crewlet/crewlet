// input.mjs: a person's input to the box's browser, the batches their hold's
// relay hands on: each read whole against this build's kinds and config.json's
// bounds, or refused whole (undeclared); answered once, in its epoch's order,
// one past a gap waiting up to control.gap_ms for the one missing, then given
// up with every seq before it; each event, and each Playwright call it makes,
// applied only under a held hold of its epoch, on the page in view, a call
// done once it returns, a dialog its page opens or control.event_ms passes;
// the modifiers a pointer, key or text event names held through it, everything
// pressed let go at every end; a key, text or copy only where the guard
// (guard.mjs) lets it, text a focus takes no inserted text in as keys. Each
// answer goes to the batch's relay, an epoch's last control.records kept for a
// batch sent again. internal/browser/boxhelper/control's package doc carries
// the argument.

import { describe } from "./common.mjs"
import { PICKER, drop, landing, lands, popup, unpaste } from "./hit.mjs"
import { LINE_CONTROLS } from "./state.mjs"

// KINDS is every kind of event this build reads, each with the members it
// requires and those it may set beside its kind.
export const KINDS = Object.freeze({
  mouse: [
    ["action", "x", "y", "frame"],
    ["button", "clicks", "modifiers"],
  ],
  wheel: [["x", "y", "dx", "dy", "frame"], ["modifiers"]],
  key: [["action"], ["key", "code", "modifiers"]],
  text: [["text", "source"], ["modifiers"]],
  tab: [["tab"], []],
  nav: [["action"], []],
  dialog: [["dialog", "action"], ["text"]],
  select: [["select"], ["value"]],
  confirm_field: [["field"], []],
  copy: [[], []],
  release: [[], []],
})

// The closed lists an event's members are read against: a key event names a
// key that types no text, or, under Alt, Control or Meta (SHORTCUT), a key
// that types a character, by its place on Playwright's US layout, whatever the
// person's layout (internal/browser's KeyCode).
export const MOUSE_ACTIONS = Object.freeze(["move", "down", "up", "click"])
export const BUTTONS = Object.freeze(["left", "middle", "right"])
export const MODIFIERS = Object.freeze(["Alt", "Control", "Meta", "Shift"])
export const NAV_ACTIONS = Object.freeze(["back", "forward", "reload"])
export const DIALOG_ACTIONS = Object.freeze(["accept", "dismiss"])
export const KEY_ACTIONS = Object.freeze(["down", "up", "press"])
export const NAMED_KEYS = Object.freeze([
  ...["Enter", "Tab", "Backspace", "Delete", "Escape", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"],
  ...["Home", "End", "PageUp", "PageDown", "Insert"],
  ...Array.from({ length: 12 }, (_, i) => `F${i + 1}`),
  ...["Shift", "Control", "Alt", "Meta", "ContextMenu"],
])
export const KEY_CODES = Object.freeze([
  ...Array.from({ length: 26 }, (_, i) => `Key${String.fromCharCode(65 + i)}`),
  ...Array.from({ length: 10 }, (_, i) => `Digit${i}`),
  ...["Minus", "Equal", "BracketLeft", "BracketRight", "Backslash", "Semicolon", "Quote", "Comma", "Period"],
  ...["Slash", "Backquote", "Space", "NumpadDivide", "NumpadMultiply", "NumpadSubtract", "NumpadAdd"],
])
export const TEXT_SOURCES = Object.freeze(["typed", "paste", "ime"])
const SHORTCUT = Object.freeze(["Alt", "Control", "Meta"])

// PRESSABLE is a character of text that goes as a key where the focus takes
// no inserted text: a printable ASCII one, each a key of Playwright's US
// layout, which its keyboard.type presses. It would press Enter for a line
// feed or a carriage return, which may submit a form or follow a link, and
// insert any other character at the frame's selection, which the guard never
// read; so text stops at any other, keys_only, which no key the box presses
// would type as the person's own keyboard did.
const PRESSABLE = /^[\x20-\x7e]$/

// REASONS is every reason the box refuses an event with, internal/browser's
// RefusalReasons: refused answers no other.
export const REASONS = Object.freeze([
  ...["dialog_open", "tab_changed", "frame_unknown", "out_of_view", "sensitive_field", "unknown_field"],
  ...["keys_only", "no_selection", "picker_hidden", "no_dialog", "no_select", "option_unknown", "no_tab"],
  ...["nav_failed", "page_crashed", "boot_changed", "not_held", "no_answer", "page_unresponsive", "undeclared"],
])

// NAVIGATE is the page's method each navigation calls.
const NAVIGATE = Object.freeze({ back: "goBack", forward: "goForward", reload: "reload" })

// BATCH_KEYS are the keys a batch record declares, dispatched_ms the relay's
// clock as it handed the batch over.
const BATCH_KEYS = new Set(["t", "v", "epoch", "seq", "boot", "events", "dispatched_ms"])

// QUIET are the kinds of event that reach the box alone: they draw nothing,
// so a batch of them alone tells the screen nothing (drew), and the page
// hears none (heard). A release draws only where it lets go of a press
// (draws).
const QUIET = Object.freeze(["copy", "confirm_field"])

// The grammars of what a batch names: a boot, and the ids of a tab, a dialog
// and a select of it, and of what a person's word lets their typing into, an
// unknown field (f) or a document (p), guard.mjs's, or a prompt's dialog (d).
const BOOT = /^[0-9a-f]{16}$/
const TAB = /^t[0-9]{1,9}$/
const DIALOG = /^d[0-9]{1,9}$/
const SELECT = /^s[0-9]{1,9}$/
const FIELD = /^[fpd][0-9]{1,9}$/

// EPOCHS is how many epochs' records are kept: the live epoch's and the one
// before it, whose batches a hub may still be retrying as the next begins.
const EPOCHS = 2

// LATE is what within answers for a call past its bound, and DONE and ASKED
// how settle says a call ended: done, or a dialog its page opened first.
const LATE = Symbol("late")
const DONE = Symbol("done")
const ASKED = Symbol("asked")

// Input is one supervisor's account of a person's input. bounds is
// launch.json's control, device_max its frames'; pages the live view's
// registry, prompts what pages ask (prompts.mjs) and guard the field a page
// has focused (guard.mjs); frame(boot, seq) the frame the screen sent of that
// boot and seq, among its last frames.kept; drew({epoch, seq, dispatched_ms,
// applied_ms}) tells the screen of a batch an event of which, applied, drew,
// applied_ms as its last event finished; hold() the hold that lives ({job,
// epoch, phase}); send(job, header) sends a record to a relay of job; and
// see(job, record) puts record in view as the person asks, the model's server
// following it.
export class Input {
  constructor({ clock, log, bounds, deviceMax, pages, prompts, guard, frame, drew, hold, send, see }) {
    this.clock = clock
    this.log = log
    this.bounds = bounds
    this.deviceMax = deviceMax
    this.pages = pages
    this.prompts = prompts
    this.guard = guard
    this.frame = frame
    this.drew = drew
    this.hold = hold
    this.send = send
    this.see = see
    // job is the job whose epochs' books are kept, the one a box runs;
    // books are its epochs', each {epoch, next, records, live, waiting}:
    // the next seq expected, the answers of the last control.records batches
    // that took their place, by seq, and the seqs being applied or waiting
    // for their turn (live) or for a batch missing before them (waiting).
    this.job = undefined
    this.books = new Map()
    // turns are the batches whose turn has come, applied one at a time, and
    // a gap's letting go in the place of the batch it gave up: applying is
    // that run, undefined once no turn waits, playing the batch it applies
    // (play's turn), whose hold each call checks, and releasing the letting
    // go under way (release), which each turn waits for.
    this.turns = []
    this.applying = undefined
    this.playing = undefined
    this.releasing = undefined
    // at is where the mouse is on each page, {x, y}. held is what the box
    // pressed on held.record's page, in order: {key} or {button, clicks};
    // offered the page whose left press opened a select's offer instead, whose
    // release the page never sees either; and back a left press held back until
    // its release (pressBack): {record, e, x, y, on, held, frameId}.
    this.at = new WeakMap()
    this.held = undefined
    this.offered = undefined
    this.back = undefined
    // tabs is the last Tab sent each page under this hold, as the guard took it
    // (tabbed).
    this.tabs = new Map()
  }

  // batch is a batch record from the relay of job, taken, or answered with
  // why it ends the relay's connection: one whose epoch is no positive
  // integer, or whose seq is none from 1 that a number holds exactly
  // (internal/browser's MaxBatchSeq), can be answered nowhere.
  batch(job, b) {
    if (!Number.isInteger(b.epoch) || b.epoch < 1 || !Number.isSafeInteger(b.seq) || b.seq < 1) return "bad_batch"
    if (job !== this.job) this.forget(job)
    const book = this.bookOf(b.epoch)
    if (book === undefined) return void this.answer(job, { epoch: b.epoch, seq: b.seq }, refused(0, "not_held"))
    const recorded = book.records.get(b.seq)
    if (recorded !== undefined) return void this.send(job, recorded)
    if (book.live.has(b.seq) || book.waiting.has(b.seq)) return void this.log("batch_joined", { epoch: b.epoch, seq: b.seq })
    if (b.seq < book.next) return void this.answer(job, b, { result: "out_of_order", applied: 0, expected: book.next })
    if (b.seq > book.next) {
      const timer = this.clock.setTimeout(() => this.gapped(job, book, b.seq), this.bounds.gap_ms)
      book.waiting.set(b.seq, { b, timer })
      return undefined
    }
    this.admit(job, book, b)
    return undefined
  }

  // forget starts the books again for job, a box running one job at a time:
  // another's epochs are numbered apart.
  forget(job) {
    for (const book of this.books.values()) this.drop(book)
    this.books = new Map()
    this.job = job
  }

  // bookOf is epoch's book, made for an epoch above the oldest kept, the
  // oldest then dropped; undefined for one older than every book kept.
  bookOf(epoch) {
    const kept = this.books.get(epoch)
    if (kept !== undefined) return kept
    const epochs = [...this.books.keys()]
    if (epochs.length >= EPOCHS && epoch < Math.min(...epochs)) return undefined
    const book = { epoch, next: 1, records: new Map(), live: new Set(), waiting: new Map() }
    this.books.set(epoch, book)
    if (this.books.size > EPOCHS) {
      const oldest = Math.min(...this.books.keys())
      this.drop(this.books.get(oldest))
      this.books.delete(oldest)
    }
    return book
  }

  // drop lets a book's waiting batches go, their timers with them.
  drop(book) {
    for (const { timer } of book.waiting.values()) this.clock.clearTimeout(timer)
    book.waiting.clear()
  }

  // admit gives b, the next its book expects, its turn, and then each
  // waiting batch it was missing before.
  admit(job, book, b) {
    for (let next = b; next !== undefined; ) {
      book.live.add(next.seq)
      book.next = next.seq + 1
      this.turns.push({ job, book, b: next })
      const waiting = book.waiting.get(book.next)
      if (waiting !== undefined) {
        this.clock.clearTimeout(waiting.timer)
        book.waiting.delete(book.next)
      }
      next = waiting?.b
    }
    this.pump()
  }

  // gapped is a batch that waited control.gap_ms for one missing before it:
  // it is given up with every seq before it not yet in its turn, each
  // answered out_of_order naming the seq after it, which its book expects
  // next. So a seq is one batch's for good: a copy of one given up is below
  // the next, and the panel numbers past them all. What is pressed is let go
  // in the turn the missing batch would have taken, the batch being applied
  // done and before any batch after it, and only where its epoch's hold is
  // still the one held, since a later hold pressed what it holds. A batch
  // waiting at the seq after it then takes its turn.
  gapped(job, book, seq) {
    const waiting = book.waiting.get(seq)
    if (waiting === undefined) return
    book.waiting.delete(seq)
    book.next = seq + 1
    const given = [waiting.b]
    for (const [below, held] of book.waiting) {
      if (below > seq) continue
      this.clock.clearTimeout(held.timer)
      book.waiting.delete(below)
      given.push(held.b)
    }
    for (const b of given) this.answer(job, b, { result: "out_of_order", applied: 0, expected: book.next })
    this.turns.push({ job, book, b: undefined })
    const following = book.waiting.get(book.next)
    if (following === undefined) return this.pump()
    this.clock.clearTimeout(following.timer)
    book.waiting.delete(book.next)
    this.admit(job, book, following.b)
  }

  // pump applies each batch whose turn has come, one at a time, in order.
  pump() {
    this.applying ??= this.drain().finally(() => {
      this.applying = undefined
    })
  }

  async drain() {
    while (this.turns.length > 0) {
      const { job, book, b } = this.turns.shift()
      if (this.releasing !== undefined) await this.releasing
      if (b === undefined) {
        if (this.heldBy(job, book.epoch)) await this.release()
        continue
      }
      const told = { drew: false }
      let outcome
      try {
        outcome = await this.play(job, b, told)
      } catch (err) {
        this.log("input_failed", { error: describe(err) })
        outcome = refused(0, "page_unresponsive")
      }
      const applied = this.clock.now()
      book.live.delete(b.seq)
      const answered = this.answer(job, b, outcome, this.counted(b))
      if (this.books.get(book.epoch) === book) {
        book.records.set(b.seq, answered)
        if (book.records.size > this.bounds.records) book.records.delete(book.records.keys().next().value)
      }
      // A batch that ends with a dialog open on the page in view, which it
      // opened or played under, is told nothing: what it led to is the dialog
      // the state names, and the page shows its change only once that is
      // answered. One that answered it ends with it closed, Playwright telling
      // a dialog closed before its answer settles.
      if (outcome.applied > 0 && told.drew && !this.prompts.dialogOn(this.pages.view?.page)) {
        this.drew({ epoch: b.epoch, seq: b.seq, dispatched_ms: b.dispatched_ms, applied_ms: applied })
      }
    }
  }

  // play is b's outcome, its turn come: refused whole where this build cannot
  // read it, or where it was made against another boot; else its events
  // applied in order while its epoch's hold holds, the first refused answered
  // at its index and none after it applied, with the text the last copy
  // applied read, told.drew set where one applied draws. turn, playing as it
  // applies, keeps the guard's finding read at its first key, text or copy
  // (found), for the page it was read on (on), until an event that may move
  // the page's focus or a key text pressed: one check a batch for a person's
  // keys. Text reads it again where the page heard anything since: an event
  // (fresh), or a modifier the text pressed or let go of.
  async play(job, b, told) {
    const events = this.read(b)
    if (events === undefined) return refused(0, "undeclared")
    if (b.boot !== this.pages.boot) return refused(0, "boot_changed")
    const turn = { job, epoch: b.epoch, found: undefined, on: undefined, fresh: false, copied: undefined }
    this.playing = turn
    let outcome = { result: "applied", applied: events.length }
    for (let i = 0; i < events.length; i++) {
      const drawn = draws(events[i], this.held)
      const why = this.holds() ? await this.event(turn, events[i]) : "not_held"
      if (why !== undefined) {
        outcome = refused(i, why)
        break
      }
      if (drawn) told.drew = true
      if (moves(events[i])) turn.found = undefined
      if (heard(events[i])) turn.fresh = false
    }
    if (turn.copied === undefined) return outcome
    return { ...outcome, copied: turn.copied.text, copied_cut: turn.copied.cut }
  }

  // holds is whether the hold of the batch being applied is held: checked at
  // each event and before each call, so an event under way as the hold ends
  // makes no call after the end let go of what it pressed (ended), answered
  // not_held where it stopped.
  holds() {
    return this.heldBy(this.playing.job, this.playing.epoch)
  }

  // heldBy is whether the hold that lives is job's at epoch, and held.
  heldBy(job, epoch) {
    const hold = this.hold()
    return hold?.job === job && hold.epoch === epoch && hold.phase === "held"
  }

  // answer sends job's relay b's outcome, as its record, and answers it. A
  // batch not applied whole is logged by its epoch, seq, the counts of its
  // kinds and its outcome but the text a copy read, never by an event's
  // words, key, value or point; one applied is not, a person's drag making
  // twenty a second.
  answer(job, b, outcome, kinds = undefined) {
    const record = { t: "outcome", v: 1, epoch: b.epoch, seq: b.seq, ...outcome }
    const { result, applied, index, reason, field, expected } = record
    if (result !== "applied") {
      this.log("batch_refused", { epoch: b.epoch, seq: b.seq, kinds, result, applied, index, reason, field, expected })
    }
    this.send(job, record)
    return record
  }

  // counted is how many events of each kind this build reads b carries, which
  // is all a log says of them.
  counted(b) {
    const kinds = {}
    for (const e of Array.isArray(b.events) ? b.events : []) {
      if (isKind(e?.kind)) kinds[e.kind] = (kinds[e.kind] ?? 0) + 1
    }
    return kinds
  }

  // read is b's events as this build reads them, or undefined where it
  // cannot read b whole: a key it does not declare, a boot off its grammar,
  // no handover instant, no event or more than control.batch_events, or an
  // event off its kind.
  read(b) {
    if (Object.keys(b).some((key) => !BATCH_KEYS.has(key))) return undefined
    if (typeof b.boot !== "string" || !BOOT.test(b.boot)) return undefined
    if (!Number.isSafeInteger(b.dispatched_ms) || b.dispatched_ms < 0) return undefined
    const events = b.events
    if (!Array.isArray(events) || events.length < 1 || events.length > this.bounds.batch_events) return undefined
    return events.every((e) => this.readable(e)) ? events : undefined
  }

  // readable is whether e is an event of a kind this build reads, with every
  // member its kind requires, none it does not declare, and each within its
  // bound.
  readable(e) {
    if (e === null || typeof e !== "object" || Array.isArray(e) || !isKind(e.kind)) return false
    const [required, optional] = KINDS[e.kind]
    const keys = Object.keys(e)
    if (keys.some((key) => key !== "kind" && !required.includes(key) && !optional.includes(key))) return false
    if (!required.every((key) => Object.hasOwn(e, key))) return false
    const b = this.bounds
    switch (e.kind) {
      case "mouse":
        if (!MOUSE_ACTIONS.includes(e.action) || !this.point(e)) return false
        if (e.button === undefined ? e.action !== "move" : !BUTTONS.includes(e.button)) return false
        if (e.clicks !== undefined && (!Number.isInteger(e.clicks) || e.clicks < 1 || e.clicks > b.clicks)) return false
        return e.clicks === undefined || e.action === "down" || e.action === "click"
      case "wheel":
        return this.point(e) && delta(e.dx, b.wheel_delta) && delta(e.dy, b.wheel_delta)
      case "key":
        if (!KEY_ACTIONS.includes(e.action) || !oneEach(e.modifiers)) return false
        if (e.key !== undefined) return e.code === undefined && NAMED_KEYS.includes(e.key)
        return KEY_CODES.includes(e.code) && (e.modifiers ?? []).some((m) => SHORTCUT.includes(m))
      case "text":
        return committed(e.text, 1, b.text_chars) && TEXT_SOURCES.includes(e.source) && shiftable(e)
      case "tab":
        return typeof e.tab === "string" && TAB.test(e.tab)
      case "nav":
        return NAV_ACTIONS.includes(e.action)
      case "dialog":
        return (
          typeof e.dialog === "string" &&
          DIALOG.test(e.dialog) &&
          DIALOG_ACTIONS.includes(e.action) &&
          (e.text === undefined || (e.action === "accept" && committed(e.text, 1, b.text_chars)))
        )
      case "confirm_field":
        return typeof e.field === "string" && FIELD.test(e.field)
      case "select":
        return (
          typeof e.select === "string" &&
          SELECT.test(e.select) &&
          (e.value === undefined || (typeof e.value === "string" && Buffer.byteLength(e.value) <= b.value_bytes))
        )
      default:
        return true
    }
  }

  // point is whether e's point, frame and modifiers are as a pointer event's
  // are read: viewport CSS pixels from 0 to frames.device_max, a frame named
  // by a boot and a seq, and each modifier at most once.
  point(e) {
    const f = e.frame
    return (
      inRange(e.x, 0, this.deviceMax) &&
      inRange(e.y, 0, this.deviceMax) &&
      f !== null &&
      typeof f === "object" &&
      Object.keys(f).every((key) => key === "boot" || key === "seq") &&
      typeof f.boot === "string" &&
      BOOT.test(f.boot) &&
      Number.isInteger(f.seq) &&
      f.seq >= 1 &&
      oneEach(e.modifiers)
    )
  }

  // event applies e of turn's batch, answering why not: a reason, or {reason,
  // field} for a field a person's word would let their typing into.
  async event(turn, e) {
    switch (e.kind) {
      case "mouse":
      case "wheel":
        return this.pointer(e)
      case "key":
      case "text":
        return this.typing(turn, e)
      case "tab":
        return this.tab(turn.job, e)
      case "nav":
        return this.nav(e)
      case "dialog":
        return this.dialog(turn, e)
      case "select":
        return this.choose(e)
      case "confirm_field":
        return void this.guard.confirm(turn.job, turn.epoch, e.field)
      case "copy":
        return this.copy(turn)
      default:
        return this.release()
    }
  }

  // choose sets the value e names on the select offered as e.select, as a
  // pointer event's call is made: refused under a dialog open on its page,
  // and done as a dialog its change opens comes.
  async choose(e) {
    const page = this.prompts.offerOn(e.select)
    const record = this.pages.view
    if (page === undefined || record?.page !== page) return "no_select"
    if (this.prompts.dialogOn(page)) return "dialog_open"
    let why
    const failed = await this.call(record, async () => {
      why = await this.prompts.choose(e.select, e.value ?? "")
    })
    return failed ?? why
  }

  // pointer applies a mouse or wheel event on the page in view: its point
  // read on the frame it names, one of the last the screen sent of this
  // boot, of the tab still in view, inside its viewport, with no dialog open
  // there; rounded once to the pixel the browser's mouse lands on, as the hit
  // test reads it; a left press on a popup select offered to the person
  // instead of dispatched, its release with it, one that would open a date,
  // time or colour input's picker refused, and one on interactive content
  // inside a colour input's label held back until its release (pressBack);
  // a middle press's frame armed first to paste nothing at its release
  // (unpaste); and otherwise the modifiers it names held, as Playwright's
  // mouse sends it.
  async pointer(e) {
    const record = this.pages.view
    if (record === undefined || record.closed) return "no_tab"
    if (record.crashed) return "page_crashed"
    const frame = this.frame(e.frame.boot, e.frame.seq)
    if (frame === undefined || frame.boot !== this.pages.boot) return "frame_unknown"
    if (frame.tab !== record.id) return "tab_changed"
    const width = frame.device_width / frame.page_scale
    const height = frame.device_height / frame.page_scale
    if (e.x >= width || e.y >= height) return "out_of_view"
    if (this.prompts.dialogOn(record.page)) return "dialog_open"
    const press = e.action === "down" || e.action === "click"
    this.prompts.touched(record.page, e.kind === "wheel" || press)
    const x = Math.min(Math.round(e.x), Math.ceil(width) - 1)
    const y = Math.min(Math.round(e.y), Math.ceil(height) - 1)
    const page = record.page
    const left = e.kind === "mouse" && e.button === "left"
    if (left && e.action === "up" && this.offered === record) {
      this.offered = undefined
      return undefined
    }
    const button = e.kind === "mouse" && e.action !== "move" ? e.button : undefined
    if (button !== undefined && this.guard.moving(record)) await this.guard.resting(record)
    let read
    if (left && e.action === "up" && this.back?.record === record) {
      const back = this.back
      this.back = undefined
      const why = await this.pressBack(record, back, x, y)
      if (why !== undefined) return why
    }
    if (left && press) {
      this.offered = undefined
      this.back = undefined
      const reading = popup(record, x, y, this.bounds, this.log)
      read = await this.within(reading)
      if (read === LATE || !this.holds()) {
        // Nothing is offered of a read past its bound or its hold: what it
        // holds is let go once it comes.
        void reading.then(({ opens }) => drop(opens))
        return read === LATE ? "no_answer" : "not_held"
      }
      const { on, opens } = read.value
      if (opens === PICKER) return "picker_hidden"
      if (opens?.held !== undefined) {
        if (e.action === "down") {
          this.back = { record, e, x, y, on, ...opens }
          return undefined
        }
      } else if (opens !== undefined) {
        // The select has the focus by now, as the press would give it.
        this.guard.pressed(record, on)
        if (e.action === "down") this.offered = record
        return void this.prompts.offer(record, opens)
      }
    }
    if (button === "middle" && press) {
      read = await this.within(unpaste(record, x, y, this.log))
      if (read === LATE || !this.holds()) return read === LATE ? "no_answer" : "not_held"
    }
    let why = await this.modifiers(record, e.modifiers ?? [])
    this.at.set(record, { x, y })
    why ??= await this.call(record, () => page.mouse.move(x, y))
    if (why !== undefined || e.action === "move") return why
    if (e.kind === "wheel") return this.call(record, () => page.mouse.wheel(e.dx, e.dy))
    read ??= await this.within(landing(record, x, y, this.log))
    if (!this.holds()) return "not_held"
    if (read === LATE && press) return "no_answer"
    if (press) this.guard.pressed(record, read.value?.on)
    else this.guard.released(record, read.value?.on)
    if (e.action === "down") {
      const clicks = e.clicks ?? 1
      return this.call(record, () => page.mouse.down({ button, clickCount: clicks }), { press: { button, clicks } })
    }
    const down = this.held?.record === record ? this.held.pressed.findLast((h) => h.button === button) : undefined
    const clickCount = e.action === "up" ? (down?.clicks ?? 1) : (e.clicks ?? 1)
    if (e.action === "click") {
      why = await this.call(record, () => page.mouse.down({ button, clickCount }), {
        press: { button, clicks: clickCount },
      })
      if (why !== undefined) return why
    }
    return this.call(record, () => page.mouse.up({ button, clickCount }), { lift: { button } })
  }

  // pressBack sends a left press held back, one on interactive content
  // inside a colour input's label, whose release elsewhere in the label
  // would have the browser click the label and open the picker: at its own
  // point, before its release at x, y is sent as any other. Refused
  // picker_hidden, nothing sent, where that release would (lands); and left
  // unsent where its point holds another node now, the release clicking
  // nothing, as a press on a node gone would.
  async pressBack(record, back, x, y) {
    const lifted = await this.within(lands(record, back, { x, y }, this.log))
    if (lifted === LATE || !this.holds()) return lifted === LATE ? "no_answer" : "not_held"
    if (lifted.value === "picker") return "picker_hidden"
    if (lifted.value === "moved") return undefined
    const clicks = back.e.clicks ?? 1
    let why = await this.modifiers(record, back.e.modifiers ?? [])
    this.at.set(record, { x: back.x, y: back.y })
    why ??= await this.call(record, () => record.page.mouse.move(back.x, back.y))
    this.guard.pressed(record, back.on)
    why ??= await this.call(record, () => record.page.mouse.down({ button: "left", clickCount: clicks }), {
      press: { button: "left", clicks },
    })
    return why
  }

  // typing applies a key or text event on the page in view, with no dialog
  // open there, where the guard lets it reach the focused field and it opens
  // no picker the screen hides (opens): a key with the modifiers it names
  // held, as Playwright's keyboard sends it, the up of one held down let go
  // wherever the focus went, since it types nothing; text as text says.
  async typing(turn, e) {
    if (e.kind === "text") return this.text(turn, e)
    const record = this.pages.view
    if (record === undefined || record.closed) return "no_tab"
    if (record.crashed) return "page_crashed"
    if (this.prompts.dialogOn(record.page)) return "dialog_open"
    const key = e.key ?? e.code
    if (e.action !== "up" || this.held?.record !== record || !this.held.pressed.some((h) => h.key === key)) {
      const field = await this.field(turn, record)
      if (field !== undefined) return field
      if (opens(turn.found.picker, e)) return "picker_hidden"
    }
    this.prompts.touched(record.page)
    const keyboard = record.page.keyboard
    const why = await this.modifiers(record, e.modifiers ?? [], key)
    if (why !== undefined) return why
    if (key === "Tab") this.tabs.set(record, this.guard.tabbed(record))
    if (e.action === "down") return this.call(record, () => keyboard.down(key), { press: { key } })
    if (e.action === "up") return this.call(record, () => keyboard.up(key), { lift: { key } })
    return this.call(record, () => keyboard.press(key))
  }

  // text applies e's committed text on the page in view, the modifiers it names
  // held and no other (Shift alone, on one space typed), by the focus the guard
  // finds, read again where the page heard an event since (fresh) or a modifier
  // the text pressed or let go of, whose own listeners may have moved it:
  // inserted whole, as an input method commits it, whatever the layout, where
  // the focus takes inserted text, since the browser commits it elsewhere at a
  // selection the focus may have left in another field; elsewhere typed a key a
  // character (PRESSABLE), the guard read again before each, the rest going by
  // the new focus's rules. A focus the guard names by an id takes it once the
  // person's word names that id. Refused part way, the answer says how many
  // characters went first (typed), none of a call left to run (LATE). The
  // package doc's "The guard" carries the argument.
  async text(turn, e) {
    const chars = [...e.text]
    let typed = 0
    const stop = (why) => (why === undefined || typed === 0 ? why : { ...reasonOf(why), typed })
    while (typed < chars.length) {
      if (!this.holds()) return stop("not_held")
      const record = this.pages.view
      if (record === undefined || record.closed) return stop("no_tab")
      if (record.crashed) return stop("page_crashed")
      if (this.prompts.dialogOn(record.page)) return stop("dialog_open")
      if (!turn.fresh) turn.found = undefined
      const unread = await this.finding(turn, record)
      if (unread !== undefined) return stop(unread)
      const found = turn.found
      const rest = chars.slice(typed)
      const why = untyped(found, rest, e.source) ?? this.asked(turn, found.field)
      if (why !== undefined) return stop(why)
      this.prompts.touched(record.page)
      const was = this.modifiersOn(record)
      const held = await this.modifiers(record, e.modifiers ?? [])
      if (held !== undefined) return stop(held)
      if (this.modifiersOn(record) !== was) {
        // The page heard a key go down or up, which its listeners may answer
        // by moving the focus or opening a dialog: all is read again first.
        turn.found = undefined
        continue
      }
      const keyboard = record.page.keyboard
      if (found.inserts) return stop(await this.call(record, () => keyboard.insertText(rest.join(""))))
      const stopped = await this.call(record, () => keyboard.type(rest[0]))
      if (stopped !== undefined) return stop(stopped)
      typed++
      turn.found = undefined
    }
    return undefined
  }

  // field is why the focused field of record's page takes no key of turn's
  // person: it is sensitive, or unknown with no word of theirs on its id, or
  // the guard's finding could not be read (finding). A safe focus that takes
  // keys alone takes them unasked: a named key or a chord carries no text.
  async field(turn, record) {
    const unread = await this.finding(turn, record)
    if (unread !== undefined) return unread
    const found = turn.found
    if (found.class === "sensitive") return "sensitive_field"
    if (found.class === "unknown") return this.asked(turn, found.field)
    return undefined
  }

  // finding reads the guard's finding on record's page into turn where turn
  // keeps none of that page's, answering why not: the read outlasted
  // control.event_ms or the hold.
  async finding(turn, record) {
    if (turn.found !== undefined && turn.on === record) return undefined
    const read = await this.checked(record)
    if (read === LATE || read.error !== undefined) return "no_answer"
    if (!this.holds()) return "not_held"
    turn.found = read.value
    turn.on = record
    turn.fresh = true
    return undefined
  }

  // checked is the guard's finding on record's page, as within answers, the guard
  // told where none waits for it any longer.
  async checked(record, how) {
    const read = await this.within(this.guard.check(record, how))
    if (read === LATE) this.guard.left(record)
    return read
  }

  // asked is unknown_field naming id, an unknown field's or a document's,
  // until turn's person's word names it in this hold; nothing for no id.
  asked(turn, id) {
    if (id === undefined || this.guard.confirmed(turn.job, turn.epoch, id)) return undefined
    return { reason: "unknown_field", field: id }
  }

  // copy reads the text selected in the focused field of the page in view,
  // or in its document, at most control.text_chars code points, into turn,
  // the guard's finding read with it, since the selection is the page's now:
  // never from a sensitive field, focused or holding a selection the focus
  // left there, and nothing selected is no_selection. Like a move, it keeps
  // a select's offer.
  async copy(turn) {
    const record = this.pages.view
    if (record === undefined || record.closed) return "no_tab"
    if (record.crashed) return "page_crashed"
    if (this.prompts.dialogOn(record.page)) return "dialog_open"
    const read = await this.checked(record, { copy: this.bounds.text_chars })
    if (read === LATE || read.error !== undefined) return "no_answer"
    if (!this.holds()) return "not_held"
    turn.found = read.value
    turn.on = record
    turn.fresh = true
    const copied = turn.found.copied
    if (turn.found.class === "sensitive" || copied?.sensitive === true) return "sensitive_field"
    if (copied === undefined || copied.text === "") return "no_selection"
    this.prompts.touched(record.page, false)
    turn.copied = copied
    return undefined
  }

  // dialog answers the open dialog e names, accepting or dismissing it: a
  // prompt's text only once the person's word names the dialog, since a page
  // can ask a prompt for anything and the guard sees no field in one, and a
  // dialog of another type answered as if it had none.
  async dialog(turn, e) {
    const type = this.prompts.typeOf(e.dialog)
    if (type === undefined) return "no_dialog"
    const text = type === "prompt" ? e.text : undefined
    if (text !== undefined && !this.guard.confirmed(turn.job, turn.epoch, e.dialog)) {
      return { reason: "unknown_field", field: e.dialog }
    }
    const answered = await this.within(this.prompts.answer(e.dialog, e.action, text))
    return answered === LATE ? "page_unresponsive" : answered.value
  }

  // modifiers presses and lets go of Alt, Control, Meta and Shift on record's
  // page until those held are want, another key held down kept, and own, a
  // key event's own key, left to that event, which a panel may name among
  // its modifiers: Playwright's mouse and keyboard read them for every move,
  // press, wheel and key, the model's own clicks among them.
  async modifiers(record, want, own) {
    const keyboard = record.page.keyboard
    for (const { key } of [...this.pressing(record)].reverse()) {
      if (!MODIFIERS.includes(key) || want.includes(key) || key === own) continue
      const why = await this.call(record, () => keyboard.up(key), { lift: { key } })
      if (why !== undefined) return why
    }
    for (const key of want) {
      if (key === own || this.pressing(record).some((h) => h.key === key)) continue
      const why = await this.call(record, () => keyboard.down(key), { press: { key } })
      if (why !== undefined) return why
    }
    return undefined
  }

  // pressing is what is held on record's page, what was held on another let
  // go first: each page has a keyboard and a mouse of its own. A press held
  // back and a select offered name their page, so they stay.
  pressing(record) {
    if (this.held?.record !== record) {
      void this.lift(this.held)
      this.held = { record, pressed: [] }
    }
    return this.held.pressed
  }

  // modifiersOn is which of MODIFIERS record's page holds down, as one string
  // to compare.
  modifiersOn(record) {
    const pressed = this.held?.record === record ? this.held.pressed : []
    return MODIFIERS.filter((m) => pressed.some((h) => h.key === m)).join(" ")
  }

  // letGo forgets one press on record's page.
  letGo(record, press) {
    if (this.held?.record !== record) return
    const at = this.held.pressed.findLastIndex((h) => h.key === press.key && h.button === press.button)
    if (at >= 0) this.held.pressed.splice(at, 1)
  }

  // release lets go of everything pressed, the last first: at a release
  // event, every end of the hold (ended), a gap that timed out and a tab
  // event. Playwright forgets a press as it sends its release, so one whose
  // call hangs still frees the model's next click. What it lets go is no
  // longer held as it starts, so the next batch waits for it (releasing):
  // pressed again meanwhile, a key would be let go after.
  release() {
    const held = this.held
    this.held = undefined
    this.offered = undefined
    this.back = undefined
    const lifting = this.lift(held)
    const releasing = Promise.allSettled([this.releasing, lifting]).then(() => {
      if (this.releasing === releasing) this.releasing = undefined
    })
    this.releasing = releasing
    return lifting
  }

  // lift lets go of what held pressed on its page, the last first, telling the
  // guard where a button's release lands, read as it is sent, both within one
  // bound.
  async lift(held) {
    if (held === undefined) return undefined
    const { record, pressed } = held
    const { mouse, keyboard } = record.page
    const { x, y } = this.at.get(record) ?? {}
    for (const { key, button } of pressed.reverse()) {
      const on = button === undefined ? undefined : this.within(landing(record, x, y, this.log))
      const up = button === undefined ? () => keyboard.up(key) : () => mouse.up({ button })
      const done = await this.within(Promise.resolve().then(up))
      if (done === LATE || done.error !== undefined) this.log("release_failed", { late: done === LATE })
      if (on !== undefined) this.guard.released(record, (await on).value?.on)
    }
    return undefined
  }

  // ended is an end of the hold, as the control tells it: what is pressed let
  // go, answered once that is done and the batch being applied has stopped,
  // which it does at its next call (holds). Then the guard looks where each Tab
  // came to, before the model's next call may move the focus, waited for by
  // nothing: a page that closed by then has no answer.
  async ended() {
    this.guard.ended()
    const tabs = [...this.tabs]
    this.tabs.clear()
    await Promise.allSettled([this.release(), this.applying])
    for (const [record, tab] of tabs) this.guard.over(record, tab).catch(() => {})
  }

  // launched is a browser launched in place of another: what was pressed in
  // the old one is forgotten, the new one holding none.
  launched() {
    this.held = undefined
    this.offered = undefined
    this.back = undefined
    this.releasing = undefined
    this.tabs.clear()
  }

  // tab puts the tab e names in view, what is pressed let go first: the
  // model's server is made to act on it, or, with no model connection of
  // job, it is brought to the front.
  async tab(job, e) {
    const record = this.pages.byID(e.tab)
    if (record === undefined) return "no_tab"
    await this.release()
    if (!this.holds()) return "not_held"
    const front = this.see(job, record)
    if (front === undefined) return undefined
    const done = await this.within(front)
    if (done === LATE) return "page_unresponsive"
    return done.error === undefined ? undefined : this.failed(record)
  }

  // nav takes the page in view back, forward or reloads it, applied once the
  // navigation commits or a dialog opens on its page, which a beforeunload
  // asks before it leaves; one that does neither within control.event_ms is
  // nav_failed and goes on, its later failure logged.
  async nav(e) {
    const record = this.pages.view
    if (record === undefined || record.closed) return "no_tab"
    if (record.crashed) return "page_crashed"
    this.prompts.touched(record.page)
    await this.guard.leaving(record, this.tabs.get(record))
    const navigate = () => record.page[NAVIGATE[e.action]]({ waitUntil: "commit" })
    return this.call(record, navigate, { late: "nav_failed", threw: "nav_failed" })
  }

  // call is fn's call on record's page, made only while the hold of the
  // batch being applied holds, what fn presses or lifts held or let go as it
  // is made, so an end's release (ended) lets go of exactly what was sent;
  // answered why not: not_held, late past control.event_ms, or threw.
  async call(record, fn, { press, lift, late = "page_unresponsive", threw = "page_crashed" } = {}) {
    if (!this.holds()) return "not_held"
    if (press !== undefined) this.pressing(record).push(press)
    if (lift !== undefined) this.letGo(record, lift)
    const ended = await this.settle(record, fn)
    if (ended === LATE) return late
    return ended instanceof Error ? this.failed(record, threw) : undefined
  }

  // settle is how fn's call on record's page ended: DONE; ASKED where a
  // dialog its page opened came first, or one was open there already (the
  // move before a wheel opened one), since the browser holds a press that
  // opens a dialog, a wheel while one is open and a navigation a
  // beforeunload asks, each until it is answered (measured on both pins);
  // LATE past control.event_ms; or the error it threw. A call still running
  // is left to run, its failure logged.
  async settle(record, fn) {
    const opening = this.prompts.opening(record.page)
    const settled = Promise.resolve()
      .then(fn)
      .then(
        () => DONE,
        (err) => err ?? new Error("rejected"),
      )
    const asked = this.prompts.dialogOn(record.page) ? Promise.resolve() : opening.opened
    const first = await this.within(Promise.race([settled, asked.then(() => ASKED)]))
    opening.stop()
    const ended = first === LATE ? LATE : first.value
    if (ended === LATE || ended === ASKED) {
      settled.then((late) => late instanceof Error && this.log("input_failed_late", { error: describe(late) }))
    } else if (ended instanceof Error) {
      this.log("input_failed", { error: describe(ended) })
    }
    return ended
  }

  // failed is why a call on record's page threw: it crashed, it closed, or
  // otherwise why.
  failed(record, why = "page_crashed") {
    if (record.crashed) return "page_crashed"
    if (record.closed) return "no_tab"
    return why
  }

  // within is what p settles as, {value} or {error}, or LATE past
  // control.event_ms on the clock, its later failure logged.
  async within(p) {
    let timer
    const late = new Promise((resolve) => {
      timer = this.clock.setTimeout(() => resolve(LATE), this.bounds.event_ms)
    })
    const settled = p.then(
      (value) => ({ value }),
      (error) => ({ error: error ?? new Error("rejected") }),
    )
    const done = await Promise.race([settled, late])
    this.clock.clearTimeout(timer)
    if (done === LATE) {
      settled.then((s) => s.error !== undefined && this.log("input_failed_late", { error: describe(s.error) }))
    } else if (done.error !== undefined) {
      this.log("input_failed", { error: describe(done.error) })
    }
    return done
  }

  // close lets the waiting batches go at the supervisor's stop.
  close() {
    for (const book of this.books.values()) this.drop(book)
    this.turns = []
  }
}

// refused is a batch refused at index for why, one of REASONS or {reason,
// field, typed}, the events before it applied.
function refused(index, why) {
  const { reason, field, typed } = reasonOf(why)
  if (!REASONS.includes(reason)) throw new Error(`the box declares no reason ${reason}`)
  return { result: "refused", applied: index, index, reason, field, typed }
}

// reasonOf is why, a reason or {reason, field, typed}, as the latter.
function reasonOf(why) {
  return typeof why === "string" ? { reason: why } : why
}

// untyped is why text whose rest is chars, of source, goes nowhere found
// says: a sensitive field takes none, nor does any focus naming itself as
// one does (named), its keys typing the person's words (sensitive_field);
// where the focus takes no inserted text, a character no key types, and a
// paste but into a date's segments, its characters keys never pressed
// (keys_only); and a space where it opens a picker the screen hides
// (picker_hidden).
function untyped(found, chars, source) {
  if (found.class === "sensitive" || found.named === true) return "sensitive_field"
  if (!found.inserts && (!PRESSABLE.test(chars[0]) || (!found.typed && source === "paste"))) return "keys_only"
  return OPENING[found.picker] !== undefined && chars.includes(" ") ? "picker_hidden" : undefined
}

// OPENING is the keys that open each picker the guard names from its field,
// focused, as measured on both pins: on a date or time input's segments,
// ArrowDown under Alt, and F4 and Space under any modifiers; on its indicator,
// which a Tab reaches, Enter but under Alt, Control or Meta; on a colour
// input, that Enter and Space under any; on a popup select, ArrowDown or
// ArrowUp under Alt, F4 but under Alt or Control, and that Enter. A key let go
// opens none, nor do the others there; a space typed opens each (untyped).
const OPENING = Object.freeze({
  calendar: Object.freeze([{ key: "ArrowDown", needs: "Alt" }, { key: "F4" }, { key: "Space" }]),
  indicator: Object.freeze([{ key: "Enter", unless: SHORTCUT }]),
  colour: Object.freeze([{ key: "Enter", unless: SHORTCUT }, { key: "Space" }]),
  menu: Object.freeze([
    { key: "ArrowDown", needs: "Alt" },
    { key: "ArrowUp", needs: "Alt" },
    { key: "F4", unless: ["Alt", "Control"] },
    { key: "Enter", unless: SHORTCUT },
  ]),
})

// opens is whether e, a key event on a field whose picker the guard named,
// opens it (OPENING), its key named or by its place.
function opens(picker, e) {
  const keys = OPENING[picker]
  if (keys === undefined || e.action === "up") return false
  const held = e.modifiers ?? []
  return keys.some(
    (k) =>
      k.key === (e.key ?? e.code) &&
      (k.needs === undefined || held.includes(k.needs)) &&
      !(k.unless ?? []).some((m) => held.includes(m)),
  )
}

// draws is whether e, applied, may change what the page shows: an event of
// any kind but QUIET's, and a release where held names a press, since the
// page sees each key or button it lets go of, a button's with a click.
function draws(e, held) {
  if (e.kind === "release") return (held?.pressed.length ?? 0) > 0
  return !QUIET.includes(e.kind)
}

// moves is whether e may move the page's focus, so the guard reads the field
// again at the next key, text or copy: a mouse event but a move, since the
// browser clicks at a release, and a press held back is sent there
// (pressBack); a release event, which lets a button go; a tab, a navigation,
// a dialog's answer, a choice, the Tab, Enter and Escape keys, and a key
// under Alt, Control or Meta, which an access key, the browser or a page's
// own shortcut may answer by focusing a field. Text asks more (heard).
function moves(e) {
  switch (e.kind) {
    case "mouse":
      return e.action !== "move"
    case "key":
      return ["Tab", "Enter", "Escape"].includes(e.key) || (e.modifiers ?? []).some((m) => SHORTCUT.includes(m))
    case "release":
    case "tab":
    case "nav":
    case "dialog":
    case "select":
      return true
    default:
      return false
  }
}

// heard is whether the page hears e, which its own listeners may answer by
// moving the focus, so text after it reads the guard again: every kind but
// QUIET's, which reach the box alone.
function heard(e) {
  return !QUIET.includes(e.kind)
}

// oneEach is whether m, an event's modifiers, names each of MODIFIERS at
// most once, where it names any.
function oneEach(m) {
  return m === undefined || (Array.isArray(m) && m.every((k) => MODIFIERS.includes(k)) && new Set(m).size === m.length)
}

// shiftable is whether e, a text, names modifiers only as internal/browser's
// Event takes them: none, or Shift alone on one space typed, which a page
// reads as Shift+Space where the space goes as its key.
function shiftable(e) {
  if (e.modifiers === undefined) return true
  const m = e.modifiers
  return e.text === " " && e.source === "typed" && Array.isArray(m) && m.length === 1 && m[0] === "Shift"
}

// committed is whether v is text a person may commit: well formed, least to
// most code points, its only controls the line feed and the tab.
function committed(v, least, most) {
  if (typeof v !== "string" || !v.isWellFormed() || v.search(LINE_CONTROLS) !== -1) return false
  let n = 0
  for (const _ of v) if (++n > most) return false
  return n >= least
}

// isKind is whether kind names a kind this build reads: a string among KINDS'
// keys, which Object.hasOwn alone also finds for an array holding one.
function isKind(kind) {
  return typeof kind === "string" && Object.hasOwn(KINDS, kind)
}

// inRange is whether v is a finite number from least to most.
function inRange(v, least, most) {
  return typeof v === "number" && Number.isFinite(v) && v >= least && v <= most
}

// delta is whether v is a finite number of at most most either way.
function delta(v, most) {
  return typeof v === "number" && Number.isFinite(v) && Math.abs(v) <= most
}
