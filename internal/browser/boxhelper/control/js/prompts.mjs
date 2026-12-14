// prompts.mjs: what a page asks a person, as the box's state reports it: every
// dialog a page of the browser opens, listened for on each context from the
// supervisor's start, and, while a person holds the browser, the popup select
// their press opened and the file chooser a page opens, on which nothing is
// ever set; and the person's answers to a dialog and a select. A dialog nobody
// would answer, as it opens and again once no hold lives, is closed as
// Playwright closes one nobody listens for, so the page goes on as it would
// without the listener. internal/browser/boxhelper/control's package doc
// carries the argument.

import { describe } from "./common.mjs"
import { choose, drop } from "./hit.mjs"
import { ID_MAX, guarded } from "./pages.mjs"

// Prompts is one supervisor's account of what its pages ask. pages is the live
// view's registry, which names each page's tab and the page in view, and draws
// a new boot once dialog ids run out; changed() is told whenever what fields()
// answers changes, and asked(page) of each dialog a page opens, before anything
// else is done with it.
export class Prompts {
  constructor({ pages, log, changed, asked }) {
    this.pages = pages
    this.log = log
    this.changed = changed
    this.asked = asked
    // open is each dialog open, in the order they opened: {id, dialog, page,
    // context}.
    this.open = []
    this.next = 1
    // contexts are the browser's contexts, each listened to for its dialogs
    // until the next browser is launched (stops).
    this.contexts = new Set()
    this.stops = []
    // hold is the person's hold that lives, its job and epoch, undefined
    // with none: while one does, every page is listened to for its file
    // chooser (watching), the newest one asked kept as chooser, {page,
    // multiple}; and the popup select a press opened is offered, {id, page,
    // read} (hit.mjs's popup), its ids counted in the boot by selects.
    this.hold = undefined
    this.watching = []
    this.chooser = undefined
    this.offered = undefined
    this.selects = 1
    // waiting is each wait for a page's next dialog (opening).
    this.waiting = new Set()
    // tracked is each page whose close drops what it asked.
    this.tracked = new WeakSet()
  }

  // launched listens on every context of the browser served, the first or a
  // relaunch's, the old browser's dialogs and file chooser gone with it.
  launched(context) {
    this.unlisten()
    this.open = []
    this.chooser = undefined
    this.withdraw()
    const browser = context.browser()
    const listen = guarded(this.log, "prompts_failed", (ctx) => this.listen(ctx))
    browser.on("context", listen)
    this.stops.push(() => browser.off("context", listen))
    for (const ctx of browser.contexts()) this.listen(ctx)
    this.changed()
  }

  // listen takes ctx's dialogs as they open and close, and its pages' file
  // choosers while a hold lives.
  listen(ctx) {
    if (this.contexts.has(ctx)) return
    this.contexts.add(ctx)
    const opened = guarded(this.log, "prompts_failed", (dialog) => this.opened(ctx, dialog))
    const closed = guarded(this.log, "prompts_failed", (dialog) => this.closed(dialog))
    const gone = () => this.contexts.delete(ctx)
    ctx.on("dialog", opened)
    ctx.on("dialogclosed", closed)
    ctx.once("close", gone)
    this.stops.push(() => {
      ctx.off("dialog", opened)
      ctx.off("dialogclosed", closed)
      ctx.off("close", gone)
    })
    if (this.hold !== undefined) this.watch(ctx)
  }

  // opened is a dialog of ctx opening: kept for whoever would answer it, a
  // person while a hold lives or another listener on its page or context,
  // and otherwise closed as Playwright closes one nobody listens for.
  opened(ctx, dialog) {
    const page = dialog.page()
    this.asked(page)
    for (const wait of this.waiting) if (wait.page === page) wait.resolve()
    if (!this.answered(ctx, page) && (this.hold === undefined || page === null)) return this.dismiss(dialog)
    this.open.push({ id: this.nextID(), dialog, page, context: ctx })
    this.track(page)
    this.changed()
  }

  // answered is whether a listener other than this one would answer a dialog
  // of page in ctx: Playwright MCP's own, on each page its model connection
  // uses, or any other on page or ctx. This one listens on ctx alone.
  answered(ctx, page) {
    return (page?.listenerCount("dialog") ?? 0) > 0 || ctx.listenerCount("dialog") > 1
  }

  // dismiss closes dialog as Playwright closes one nobody listens for: a
  // beforeunload accepted, so the page leaves as it was asked to, and any
  // other dismissed. One already answered meanwhile is passed over.
  dismiss(dialog) {
    const settled = dialog.type() === "beforeunload" ? dialog.accept() : dialog.dismiss()
    settled.catch((err) => this.log("dialog_unclosed", { error: describe(err) }))
  }

  // closed is a dialog closing, however it was answered.
  closed(dialog) {
    const before = this.open.length
    this.open = this.open.filter((d) => d.dialog !== dialog)
    if (this.open.length !== before) this.changed()
  }

  // track drops what page asked once it closes, a crashed page's dialog
  // among it, which no dialogclosed may follow.
  track(page) {
    if (page === null || this.tracked.has(page)) return
    this.tracked.add(page)
    page.once(
      "close",
      guarded(this.log, "prompts_failed", () => this.gone(page)),
    )
  }

  // gone is page closing: its dialogs, its select offered and its file
  // chooser go with it.
  gone(page) {
    const before = this.open.length
    this.open = this.open.filter((d) => d.page !== page)
    const asked = this.chooser?.page === page
    if (asked) this.chooser = undefined
    if (this.offered?.page === page) this.withdraw()
    if (asked || this.open.length !== before) this.changed()
  }

  // nextID is the next dialog id of the boot; past ID_MAX the registry draws a
  // new boot and the open dialogs are numbered again from d1, as tabs are.
  nextID() {
    if (this.next > ID_MAX) {
      this.pages.renew()
      this.next = 1
      for (const d of this.open) d.id = `d${this.next++}`
    }
    return `d${this.next++}`
  }

  // held is the person's hold that lives, as the state reports it, undefined
  // with none. While one does, every page's file chooser is listened for. At
  // its end the file chooser goes; and once no hold lives, the listening stops
  // and each dialog still open that nobody would answer now is closed as
  // Playwright would have closed it, while a later epoch placed over the hold
  // keeps them for its person, who would.
  held(hold) {
    const was = this.hold
    if (was?.job === hold?.job && was?.epoch === hold?.epoch) return
    this.hold = hold
    if (was === undefined) {
      for (const ctx of this.contexts) this.watch(ctx)
      return
    }
    const asked = this.chooser !== undefined
    this.chooser = undefined
    this.withdraw()
    if (hold === undefined) {
      this.unwatch()
      for (const d of this.open) {
        if (!this.answered(d.context, d.page)) this.dismiss(d.dialog)
      }
    }
    if (asked) this.changed()
  }

  // watch listens to each page of ctx, and each it opens, for the file chooser
  // a page asks, which a listener makes Playwright hold back from the browser.
  watch(ctx) {
    const add = guarded(this.log, "prompts_failed", (page) => this.watchPage(page))
    ctx.on("page", add)
    this.watching.push(() => ctx.off("page", add))
    for (const page of ctx.pages()) this.watchPage(page)
  }

  // watchPage keeps the newest file chooser page asks, without setting
  // anything on it, until the hold's end, the person's next act on page
  // (touched) or page's next navigation, which withdraws its select offered
  // too.
  watchPage(page) {
    const asked = guarded(this.log, "prompts_failed", (chooser) => {
      this.chooser = { page, multiple: chooser.isMultiple() }
      this.track(page)
      this.changed()
    })
    const navigated = guarded(this.log, "prompts_failed", (frame) => {
      if (frame !== page.mainFrame()) return
      if (this.offered?.page === page) this.withdraw()
      if (this.chooser?.page !== page) return
      this.chooser = undefined
      this.changed()
    })
    page.on("filechooser", asked)
    page.on("framenavigated", navigated)
    this.watching.push(() => {
      page.off("filechooser", asked)
      page.off("framenavigated", navigated)
    })
  }

  unwatch() {
    for (const stop of this.watching.splice(0)) stop()
  }

  // offer is a person's press on record's popup select, read whole (read,
  // hit.mjs's popup): offered in the state under an id of the boot, in place
  // of the one offered before.
  offer(record, read) {
    this.withdraw()
    if (this.selects > ID_MAX) {
      this.pages.renew()
      this.selects = 1
    }
    this.offered = { id: `s${this.selects++}`, page: record.page, read }
    this.track(record.page)
    this.changed()
  }

  // withdraw takes the select offered out of the state, letting go of what
  // its read holds.
  withdraw() {
    if (this.offered === undefined) return
    drop(this.offered.read)
    this.offered = undefined
    this.changed()
  }

  // offerOn is the page of the select offered as id, undefined for none.
  offerOn(id) {
    return this.offered?.id === id ? this.offered.page : undefined
  }

  // choose is the person's choice of value on the select offered as id: the
  // offer taken out of the state as it is made, as a popup closes at a
  // choice, and the value set in the page, or why not; a value it did not
  // offer enabled keeps the offer.
  async choose(id, value) {
    const offered = this.offered
    if (offered === undefined || offered.id !== id) return "no_select"
    if (!offered.read.options.some((o) => o.value === value && !o.disabled)) return "option_unknown"
    this.offered = undefined
    this.touched(offered.page)
    this.changed()
    try {
      return await choose(offered.read, value)
    } finally {
      drop(offered.read)
    }
  }

  // touched is a person's event on page: its file chooser, read, leaves the
  // state, and, where the event may close a popup as a press, a wheel, a
  // key, text, a navigation or an answer may, so does its select offered. A
  // move does not, the person's pointer crossing the page to the menu, nor
  // does a copy, which changes nothing there.
  touched(page, closes = true) {
    if (closes && this.offered?.page === page) this.withdraw()
    if (this.chooser?.page !== page) return
    this.chooser = undefined
    this.changed()
  }

  // viewed is a page, or none, coming into view: a select offered on another
  // is withdrawn, as a popup closes once its page is hidden.
  viewed(record) {
    if (this.offered !== undefined && this.offered.page !== record?.page) this.withdraw()
  }

  // dialogOn is whether page shows a dialog open.
  dialogOn(page) {
    return this.open.some((d) => d.page === page)
  }

  // typeOf is the type of the open dialog id, undefined for none open.
  typeOf(id) {
    return this.open.find((open) => open.id === id)?.dialog.type()
  }

  // answer is the person's answer to the open dialog id, accept or dismiss,
  // or why not: a dialog closed meanwhile is no dialog. A prompt accepted
  // answers text, or without any its default, as one a person accepts
  // untouched does.
  async answer(id, action, text = undefined) {
    const d = this.open.find((open) => open.id === id)
    if (d === undefined) return "no_dialog"
    if (d.page !== null) this.touched(d.page)
    const { dialog } = d
    try {
      await (action === "accept" ? dialog.accept(text ?? dialog.defaultValue()) : dialog.dismiss())
    } catch {
      return "no_dialog"
    }
    return undefined
  }

  // opening is a wait for page's next dialog: opened settles as one opens,
  // and stop ends the wait.
  opening(page) {
    const wait = { page }
    const opened = new Promise((resolve) => {
      wait.resolve = resolve
    })
    this.waiting.add(wait)
    return { opened, stop: () => this.waiting.delete(wait) }
  }

  unlisten() {
    this.unwatch()
    for (const stop of this.stops.splice(0)) stop()
    this.contexts = new Set()
  }

  // fields are the state's fields of what pages ask: every open dialog of a
  // page the registry numbers, the page in view's first and then the newest,
  // {id, tab, type, message, default}, as its page wrote them; the select
  // offered, {id, tab, cut, options}; and the file chooser asked while a hold
  // lives, {tab, multiple}. The state cuts them to its bounds (state.mjs).
  fields() {
    const view = this.pages.view?.page
    const ordered = [...this.open.filter((d) => d.page === view), ...this.open.filter((d) => d.page !== view).reverse()]
    const dialogs = []
    for (const d of ordered) {
      const tab = this.pages.tabOf(d.page)
      if (tab === undefined) continue
      const { dialog } = d
      dialogs.push({ id: d.id, tab, type: dialog.type(), message: dialog.message(), default: dialog.defaultValue() })
    }
    const fields = { dialogs }
    const offered = this.offered
    const on = offered === undefined ? undefined : this.pages.tabOf(offered.page)
    if (on !== undefined) {
      fields.select = { id: offered.id, tab: on, cut: offered.read.cut, options: offered.read.options }
    }
    const tab = this.chooser === undefined ? undefined : this.pages.tabOf(this.chooser.page)
    if (tab !== undefined) fields.file_chooser = { tab, multiple: this.chooser.multiple }
    return fields
  }

  // close stops listening at the supervisor's stop and forgets what was
  // asked, so the hold's end that follows closes nothing in a closing browser.
  close() {
    this.unlisten()
    this.open = []
    this.chooser = undefined
    drop(this.offered?.read)
    this.offered = undefined
    this.hold = undefined
  }
}
