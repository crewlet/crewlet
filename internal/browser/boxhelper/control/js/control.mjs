// control.mjs: a person's control of the box's browser, as the live view
// (live.mjs) composes it: the hold (hold.mjs), answering the model's calls
// through the supervisor's gate, told their count, and cutting them off
// through it; each hold's report (report.mjs), gathered from the live view's
// pages and sent once its hold ends, to a relay of its job alone; the ends
// the model was not told of (ends.mjs), told once at the gate with their
// tabs; and what the browser's pages ask a person (prompts.mjs). Handed
// relay.sock's hold and ended records, each browser launched, and told which
// jobs connect by the live view, whose state reports the hold and what pages
// ask. helper.mjs composes it. internal/browser/boxhelper/control's package
// doc carries the argument.

import { Ends } from "./ends.mjs"
import { Hold } from "./hold.mjs"
import { Prompts } from "./prompts.mjs"
import { Report } from "./report.mjs"

// control is a person's control on the supervisor s, as live.mjs's
// attachment takes one: view.pages is the live view's registry of pages,
// view.changed() is told whenever what the control puts in the state changes,
// and view.send(job, header) sends a record to a relay of job, answering
// whether one was linked.
export function control(s, view) {
  return new Control(s, view)
}

class Control {
  constructor(s, view) {
    this.view = view
    this.log = s.io.log
    this.bounds = s.launch.control
    this.ends = new Ends({ bounds: s.launch.control, words: s.launch.words, log: s.io.log })
    this.prompts = new Prompts({ pages: view.pages, log: s.io.log, changed: () => view.changed() })
    // report is the live hold's, as it gathers; unsent is each report whose
    // job's relay was not linked as it ended, {job, report}, oldest first.
    this.report = undefined
    this.unsent = []
    this.hold = new Hold({
      clock: s.clock,
      log: s.io.log,
      bounds: s.launch.control,
      cut: (job, text) => {
        if (this.report !== undefined) this.report.cut = true
        s.cut(job, text)
      },
      changed: () => {
        this.prompts.held(this.hold.state())
        view.changed()
      },
      placed: (job, epoch) => {
        this.report = new Report({ bounds: s.launch.control, titleChars: s.launch.state.title_chars, epoch })
      },
      over: (job, epoch, lost) => this.over(job, epoch, lost),
    })
    view.pages.observe({
      opened: (record) => this.report?.open(record),
      closed: (record) => this.report?.close(record),
      committed: (record, url) => this.report?.committed(url),
    })
  }

  // launched is a browser the supervisor serves, the first or a relaunch's,
  // whose pages' dialogs are listened for from then on.
  launched(context) {
    this.prompts.launched(context)
  }

  // hooks are the supervisor's hooks the control answers, beside the live
  // view's own: a call of the job a hold lives for is refused in its words,
  // counted in its report, and any other call is told of the ends the model
  // was not told of, once, their tabs fenced as the call's connection fences.
  hooks() {
    return {
      gate: (job, call) => {
        const refusal = this.hold.gate(job)
        if (refusal === undefined) return this.ends.deny(call)
        if (this.report !== undefined) this.report.refused += 1
        return refusal
      },
      onFlight: (job, n) => this.hold.flown(job, n),
    }
  }

  // plays is what of a person's control the box plays, which its check-in
  // names: the hold.
  plays() {
    return ["hold"]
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

  // over is a hold of job's epoch that ended: the end the model is to be told
  // of takes its report's tabs, and the report is sent to a relay of job, or
  // kept for one, at most control.untold of them, the newest.
  over(job, epoch, lost) {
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

  // record is a hold or an ended record from the relay of job, taken, or
  // answered with why it ends the relay's connection.
  record(job, header) {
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
    this.prompts.close()
    this.hold.close()
  }
}
