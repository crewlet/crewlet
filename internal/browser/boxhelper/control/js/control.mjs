// control.mjs: a person's control of the box's browser, as the live view
// (live.mjs) composes it: the hold (hold.mjs), answering the model's calls
// through the supervisor's gate, told their count, and cutting them off
// through it; the ends the model was not told of (ends.mjs), told once at
// the gate; and what the browser's pages ask a person (prompts.mjs). Handed
// relay.sock's hold and ended records, each browser launched, and told which
// jobs connect by the live view, whose state reports the hold and what pages
// ask. helper.mjs composes it. internal/browser/boxhelper/control's package
// doc carries the argument.

import { Ends } from "./ends.mjs"
import { Hold } from "./hold.mjs"
import { Prompts } from "./prompts.mjs"

// control is a person's control on the supervisor s, as live.mjs's
// attachment takes one: view.pages is the live view's registry of pages, and
// view.changed() is told whenever what the control puts in the state changes.
export function control(s, view) {
  return new Control(s, view)
}

class Control {
  constructor(s, view) {
    this.ends = new Ends({ bounds: s.launch.control, closing: s.launch.words.closing, log: s.io.log })
    this.prompts = new Prompts({ pages: view.pages, log: s.io.log, changed: () => view.changed() })
    this.hold = new Hold({
      clock: s.clock,
      log: s.io.log,
      bounds: s.launch.control,
      cut: (job, text) => s.cut(job, text),
      changed: () => {
        this.prompts.held(this.hold.state())
        view.changed()
      },
      over: (job, epoch, lost) => this.ends.held(job, epoch, lost),
    })
  }

  // launched is a browser the supervisor serves, the first or a relaunch's,
  // whose pages' dialogs are listened for from then on.
  launched(context) {
    this.prompts.launched(context)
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
