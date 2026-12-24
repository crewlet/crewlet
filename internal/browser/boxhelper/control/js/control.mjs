// control.mjs: a person's control of the box's browser, attached to the live
// view (live.mjs): the hold (hold.mjs), answering the model's calls through
// the supervisor's gate, told their count, and cutting them off through it;
// each hold's report (report.mjs), sent once its hold ends to a relay of its
// job alone; the ends the model was not told of (ends.mjs), told once at the
// gate with their tabs; what the browser's pages ask a person (prompts.mjs);
// the field the page in view has focused (guard.mjs); the person's input
// (input.mjs); and, while held, the tab the model acts on kept the person's.
// The live view hands it relay.sock's hold, ended, told and batch records,
// the browsers launched, the frames sent and the jobs that connect, and puts
// the hold and what pages ask in its state. helper.mjs composes it;
// boxhelper/control's package doc carries the argument.

import { describe } from "./common.mjs"
import { Ends } from "./ends.mjs"
import { Guard } from "./guard.mjs"
import { Hold } from "./hold.mjs"
import { Input } from "./input.mjs"
import { shows, tabsListed } from "./pages.mjs"
import { Prompts } from "./prompts.mjs"
import { Report } from "./report.mjs"

// tabIn is the place of Tab among the keys a call of tool with args presses, -1
// for none: Playwright presses those of a browser_press_key's chord in turn. No
// other tool the model may call presses it: browser_type commits a tab character
// as text, typing slowly too, it and browser_fill_form press nothing but Enter
// and Delete otherwise, and a key browser_evaluate's script dispatches moves no
// focus.
const tabIn = (tool, args) => (tool === "browser_press_key" ? String(args?.key).split("+").indexOf("Tab") : -1)

// control is a person's control on the supervisor s, as live.mjs's
// attachment takes one: view.pages is the live view's registry of pages,
// view.changed() is told whenever what the control puts in the state changes,
// view.send(job, header) sends a record to a relay of job, answering whether
// one was linked, view.frame(boot, seq) is the frame of that boot and seq
// among the last the screen sent, view.drew(batch) tells the screen of a
// batch that drew (Input's drew), and view.asked(page) of a dialog page opened
// (Prompts' asked).
export function control(s, view) {
  return new Control(s, view)
}

class Control {
  constructor(s, view) {
    this.s = s
    this.view = view
    this.clock = s.clock
    this.log = s.io.log
    this.bounds = s.launch.control
    this.ends = new Ends({ bounds: s.launch.control, words: s.launch.words, log: s.io.log })
    this.prompts = new Prompts({
      pages: view.pages,
      log: s.io.log,
      changed: () => view.changed(),
      asked: (page) => view.asked(page),
    })
    this.guard = new Guard({ clock: s.clock, pages: view.pages, log: s.io.log, bounds: s.launch.control })
    // report is the live hold's, as it gathers; unsent is each report whose
    // job's relay was not linked as it ended, {job, report}, oldest first.
    this.report = undefined
    this.unsent = []
    // pinned is the held hold the page in view is kept for, {job, epoch};
    // following the supervisor's own tab calls under way, again whether the
    // view moved meanwhile; released the last end's letting go of what the
    // person pressed (Input's ended); and settling, once a held hold ends, its
    // job and refusal while the gate waits for those calls and that letting
    // go before it lets the model on, so its next call reads the tab the
    // person left, nothing of theirs pressed.
    this.pinned = undefined
    this.following = undefined
    this.again = false
    this.released = undefined
    this.settling = undefined
    // tabbing is what each call of the model's that presses Tab told the guard
    // (sends), [record, tab] of each page.
    this.tabbing = new WeakMap()
    this.hold = new Hold({
      clock: s.clock,
      log: s.io.log,
      bounds: s.launch.control,
      cut: (job, text) => {
        if (this.report !== undefined) this.report.cut = true
        s.cut(job, text)
      },
      changed: () => {
        const held = this.hold.state()
        this.prompts.held(held)
        this.tabs(held)
        view.changed()
      },
      placed: (job, epoch) => {
        this.report = new Report({ bounds: s.launch.control, titleChars: s.launch.state.title_chars, epoch })
      },
      over: (job, epoch, lost, refusal) => this.over(job, epoch, lost, refusal),
    })
    this.input = new Input({
      clock: s.clock,
      log: s.io.log,
      bounds: s.launch.control,
      deviceMax: s.launch.frames.device_max,
      pages: view.pages,
      prompts: this.prompts,
      guard: this.guard,
      frame: view.frame,
      drew: view.drew,
      hold: () => this.hold.state(),
      send: (job, header) => view.send(job, header),
      see: (job, record) => this.see(job, record),
    })
    view.pages.observe({
      opened: (record) => this.report?.open(record),
      closed: (record) => this.report?.close(record),
      committed: (record, url) => this.report?.committed(url),
      viewed: (record) => {
        this.prompts.viewed(record)
        if (this.pinned !== undefined) this.follow(this.pinned.job)
      },
    })
  }

  // launched is a browser the supervisor serves, the first or a relaunch's,
  // whose pages' dialogs are listened for from then on, and which holds
  // nothing a person pressed.
  launched(context) {
    this.prompts.launched(context)
    this.input.launched()
  }

  // hooks are the supervisor's hooks the control answers, beside the live
  // view's own: a call of the job a hold lives for is refused in its words,
  // counted in its report, as is one while a held hold's end waits for the
  // supervisor's tab calls and its letting go (tabs), uncounted; any other
  // call is told of the ends the model was not told of, once, their tabs
  // fenced as the call's connection fences; and one that goes on is told the
  // guard (sends).
  hooks() {
    return {
      gate: (job, call) => {
        const refusal = this.hold.gate(job)
        if (refusal === undefined) {
          const said = this.settled(job) ?? this.ends.deny(call)
          if (said === undefined) this.sends(call)
          return said
        }
        if (this.report !== undefined) this.report.refused += 1
        return refusal
      },
      onFlight: (job, n, answered, failed) => {
        this.hold.flown(job, n)
        // A call that ran out of time goes on, so a Tab after another key may be
        // sent yet.
        if (failed && tabIn(answered.tool, answered.args) > 0) return undefined
        // The model reads the answer once the guard looked, or could not in time:
        // its next call may follow at once, and move the focus first.
        const looks = (this.tabbing.get(answered) ?? []).map(([record, tab]) => this.guard.over(record, tab).catch(() => {}))
        return looks.length > 0 ? this.guard.paused(Promise.all(looks)) : undefined
      },
    }
  }

  // sends tells the guard, before the server has it, what a call of the model's
  // may do to the focus of the tab it acts on: press Tab, or cross one still on
  // its way. That is the server's current tab, or any where that is not known, as
  // beside another call, which may be changing it. What was told stands however
  // the call ends: only an answer the Tab was sent before has the guard look
  // where that came to.
  // The model's own click is not covered (doc.go's "The box's claim").
  sends(call) {
    const { order, current, astray } = this.view.pages.mirror ?? { order: [] }
    const alone = this.hold.flight.n === 0
    const records = alone && !astray && current !== undefined ? [current] : order
    const tab = tabIn(call.tool, call.args) >= 0
    if (tab) this.tabbing.set(call, records.map((record) => [record, this.guard.tabbed(record)]))
    if (!tab || !alone) for (const record of records) this.guard.crossed(record)
  }

  // plays is what of a person's control the box plays, which its check-in
  // names: the hold, and a person's input in batches.
  plays() {
    return ["hold", "batch"]
  }

  // tabs is the hold, as the state reports it, changed: while held the page
  // in view stays the person's and the model's server is made to act on it;
  // once that ends, the gate waits for the tab calls under way and the end's
  // letting go (over), at most control.event_ms, then the view follows the
  // model's moves again, logged hold_settled, late where the bound came first.
  tabs(held) {
    if (held?.phase === "held") {
      const was = this.pinned
      this.pinned = { job: held.job, epoch: held.epoch }
      this.settling = undefined
      this.view.pages.pin()
      if (was?.job !== held.job || was?.epoch !== held.epoch) this.follow(held.job)
      return
    }
    const was = this.pinned
    if (was === undefined) return
    this.pinned = undefined
    const settling = { job: was.job, refusal: this.refusal }
    this.settling = settling
    let timer
    const settled = (late) => {
      this.clock.clearTimeout(timer)
      if (this.settling !== settling) return
      this.settling = undefined
      this.view.pages.unpin()
      this.log("hold_settled", { epoch: was.epoch, late })
    }
    timer = this.clock.setTimeout(() => settled(true), this.bounds.event_ms)
    Promise.all([this.follow(was.job), this.released]).then(() => settled(false))
  }

  // settled is the refusal of a call of job's model while the tab calls a
  // held hold's end waits for are under way: its own words, as no call may
  // read a tab the person did not leave.
  settled(job) {
    return this.settling?.job === job ? this.settling.refusal : undefined
  }

  // follow makes job's model's server act on the page in view, where a model
  // connection of job is live and its server's current tab is another: its
  // own browser_tabs list first, since a select reads no tab the server has
  // not loaded, then a select of the page's index, once the list's count and
  // the page's line agree with the registry's mirror of the server's tabs.
  // A move while one is under way follows once it is done.
  follow(job) {
    if (this.following !== undefined) {
      this.again = true
      return this.following
    }
    this.following = (async () => {
      do {
        this.again = false
        await this.followOnce(job)
      } while (this.again)
    })()
      .catch((err) => this.log("tabs_unfollowed", { error: describe(err) }))
      .finally(() => {
        this.following = undefined
      })
    return this.following
  }

  async followOnce(job) {
    const pages = this.view.pages
    const m = pages.mirror
    const view = pages.view
    if (m === undefined || m.job !== job || view === undefined || m.current === view) return
    const listed = tabsListed(await this.s.call(job, "browser_tabs", { action: "list" }))
    if (pages.mirror !== m || pages.view !== view) {
      this.again = true
      return
    }
    const index = m.order.indexOf(view)
    if (listed === undefined || listed.count !== m.order.length || index < 0 || !shows(listed.lines[index], view)) {
      return this.log("tabs_disagree", { action: "follow", listed: listed?.count ?? null, kept: m.order.length })
    }
    await this.s.call(job, "browser_tabs", { action: "select", index })
  }

  // see puts record in view as a person's tab event asks: where a model
  // connection of job is live, its server follows the view; else the page is
  // brought to the front, the promise of which it answers.
  see(job, record) {
    const pages = this.view.pages
    pages.see(record)
    return pages.mirror?.job === job ? undefined : record.page.bringToFront()
  }

  // relayed is a relay of job saying its hello on relay.sock: a hold of
  // another job ends, and each report waiting is sent where it is job's and
  // dropped where it is another's, whose hub alone would take it.
  relayed(job) {
    this.hold.relayed(job)
    for (const { job: of, report } of this.unsent.splice(0)) {
      if (of !== job || !this.view.send(job, report)) this.log("report_dropped", { why: "other_job" })
    }
  }

  // over is a hold of job's epoch that ended: what the person pressed is let
  // go, once the event under way has stopped too, the end the model is to be
  // told of takes its report's tabs, and the report is sent to a relay of
  // job, or kept for one, at most control.untold of them, the newest.
  over(job, epoch, lost, refusal) {
    this.refusal = refusal
    this.released = this.input.ended()
    const report = this.report?.done()
    this.report = undefined
    if (report === undefined) return this.ends.held(job, epoch, lost, undefined)
    this.ends.held(job, epoch, lost, { opened: report.tabs_opened, closed: report.tabs_closed, more: report.more })
    if (this.view.send(job, report)) return
    this.unsent.push({ job, report })
    if (this.unsent.length > this.bounds.untold) {
      this.unsent.shift()
      this.log("report_dropped", { why: "unsent" })
    }
  }

  // model is the model connection's job, undefined once it closed.
  model(job) {
    this.hold.model(job)
  }

  // record is a hold, an ended, a told or a batch record from the relay of
  // job, taken, or answered with why it ends the relay's connection.
  record(job, header) {
    if (header.t === "batch") return this.input.batch(job, header)
    if (header.t === "told") {
      const refused = this.ends.checkTold(header)
      if (refused === undefined) this.ends.toldOf(job, header.epoch)
      return refused
    }
    if (header.t !== "ended") return this.hold.restated(job, header)
    const refused = this.ends.check(header)
    if (refused !== undefined) return refused
    if (this.ends.ended(job, header.epoch, header.words)) this.hold.closed(job, header.epoch)
    return undefined
  }

  // fields are the state's fields of the control: the hold, while one lives,
  // and what the browser's pages ask a person.
  fields() {
    const hold = this.hold.state()
    return { ...(hold === undefined ? {} : { hold }), ...this.prompts.fields() }
  }

  close() {
    this.input.close()
    this.prompts.close()
    this.hold.close()
  }
}
