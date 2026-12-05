// control.mjs: a person's control of the box's browser, as the live view
// (live.mjs) composes it: the hold (hold.mjs), answering the model's calls
// through the supervisor's gate, told their count, and cutting them off
// through it; handed relay.sock's hold records and told which jobs connect by
// the live view, whose state reports the hold. helper.mjs composes it.
// internal/browser/boxhelper/control's package doc carries the argument.

import { Hold } from "./hold.mjs"

// control is a person's control on the supervisor s, as live.mjs's
// attachment takes one: view.changed() is told whenever the hold the state
// reports changes.
export function control(s, view) {
  return new Control(s, view)
}

class Control {
  constructor(s, view) {
    this.hold = new Hold({
      clock: s.clock,
      log: s.io.log,
      bounds: s.launch.control,
      cut: (job, text) => s.cut(job, text),
      changed: () => view.changed(),
    })
  }

  // hooks are the supervisor's hooks the control answers, beside the live
  // view's own.
  hooks() {
    return {
      gate: (job) => this.hold.gate(job),
      onFlight: (job, n) => this.hold.flown(job, n),
    }
  }

  // relayed is a relay of job saying its hello on relay.sock.
  relayed(job) {
    this.hold.relayed(job)
  }

  // model is the model connection's job, undefined once it closed.
  model(job) {
    this.hold.model(job)
  }

  // record is a hold record from the relay of job, taken, or answered with
  // why it ends the relay's connection.
  record(job, header) {
    return this.hold.restated(job, header)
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
