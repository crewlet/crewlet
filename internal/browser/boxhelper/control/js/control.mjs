// control.mjs: a person's control of the box's browser, as the live view
// (live.mjs) composes it: the hold (hold.mjs), answering the model's calls
// through the supervisor's gate, told their count, and cutting them off
// through it; and the ends the model was not told of (ends.mjs), told once at
// the gate. Handed relay.sock's hold and ended records and told which jobs
// connect by the live view, whose state reports the hold. helper.mjs composes
// it. internal/browser/boxhelper/control's package doc carries the argument.

import { Ends } from "./ends.mjs"
import { Hold } from "./hold.mjs"

// control is a person's control on the supervisor s, as live.mjs's
// attachment takes one: view.changed() is told whenever the hold the state
// reports changes.
export function control(s, view) {
  return new Control(s, view)
}

class Control {
  constructor(s, view) {
    this.ends = new Ends({ bounds: s.launch.control, closing: s.launch.words.closing, log: s.io.log })
    this.hold = new Hold({
      clock: s.clock,
      log: s.io.log,
      bounds: s.launch.control,
      cut: (job, text) => s.cut(job, text),
      changed: () => view.changed(),
      over: (job, epoch, lost) => this.ends.held(job, epoch, lost),
    })
  }

  // hooks are the supervisor's hooks the control answers, beside the live
  // view's own: a call of the job a hold lives for is refused in its words,
  // and any other call is told of the ends the model was not told of, once.
  hooks() {
    return {
      gate: (job) => this.hold.gate(job) ?? this.ends.deny(),
      onFlight: (job, n) => this.hold.flown(job, n),
    }
  }

  // plays is what of a person's control the box plays, which its check-in
  // names: the hold.
  plays() {
    return ["hold"]
  }

  // relayed is a relay of job saying its hello on relay.sock.
  relayed(job) {
    this.hold.relayed(job)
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

  // fields are the state's fields of the control: the hold, while one lives.
  fields() {
    const hold = this.hold.state()
    return hold === undefined ? {} : { hold }
  }

  close() {
    this.hold.close()
  }
}
