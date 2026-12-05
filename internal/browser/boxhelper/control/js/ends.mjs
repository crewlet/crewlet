// ends.mjs: what the model is told of a person's holds that ended. Every end
// the model was not told of is kept, one an epoch of a job, in the engine's
// words, at most control.untold of them, the newest; the first browser call
// after them is answered with all of them and words.closing once (deny-once),
// which clears them. Untold ends are the supervisor's, not a job's: the next
// job's model works in the browser a person left.
// internal/browser/boxhelper/control's package doc carries the argument.

// ENDED_KEYS are the keys an ended record declares: its type and version,
// the epoch it ended and the engine's words for how.
const ENDED_KEYS = new Set(["t", "v", "epoch", "words"])

// Ends is one supervisor's untold ends. bounds is launch.json's control:
// untold, the most ends kept, and words_bytes, the most an end's words may
// take. closing is words.closing, the engine's words that close what the
// model is told of the ends.
export class Ends {
  constructor({ bounds, closing, log }) {
    this.bounds = bounds
    this.closing = closing
    this.log = log
    // untold is each end the model was not told of, {job, epoch, words}, in
    // the order the ends came, a job's by epoch.
    this.untold = []
    // came is the newest epochs whose ended came, at most control.untold:
    // an ended applies once an epoch, and a repeat changes nothing.
    this.came = []
  }

  // check is why h, an ended record, is none this box takes, or undefined:
  // an epoch of at least 1, words of 1 to words_bytes bytes, and no key
  // this build does not declare, since a record makes its reader act.
  check(h) {
    if (Object.keys(h).some((key) => !ENDED_KEYS.has(key))) return "bad_ended"
    if (!Number.isInteger(h.epoch) || h.epoch < 1) return "bad_ended"
    const words = h.words
    if (typeof words !== "string" || words === "" || Buffer.byteLength(words) > this.bounds.words_bytes) {
      return "bad_ended"
    }
    return undefined
  }

  // ended takes the engine's words for job's epoch, answering whether they
  // are the first for it. The epoch's untold end takes them; where it has
  // none, its end told already in the hold's own words or never placed here,
  // one is kept with them, so the engine's account still reaches the model.
  ended(job, epoch, words) {
    if (this.came.some((e) => e.job === job && e.epoch === epoch)) return false
    this.came.push({ job, epoch })
    if (this.came.length > this.bounds.untold) this.came.shift()
    const end = this.untold.find((e) => e.job === job && e.epoch === epoch)
    if (end !== undefined) end.words = words
    else this.keep({ job, epoch, words })
    return true
  }

  // held is a hold of job's epoch that ended here, lost the hold's own words
  // for an end the box never heard: kept unless the epoch has an untold end.
  held(job, epoch, lost) {
    if (this.untold.some((e) => e.job === job && e.epoch === epoch)) return
    this.keep({ job, epoch, words: lost })
  }

  // keep places end after every untold end before it, a job's by epoch, and
  // keeps the newest control.untold.
  keep(end) {
    let at = this.untold.length
    while (at > 0 && this.untold[at - 1].job === end.job && this.untold[at - 1].epoch > end.epoch) at -= 1
    this.untold.splice(at, 0, end)
    if (this.untold.length > this.bounds.untold) this.untold.splice(0, this.untold.length - this.bounds.untold)
  }

  // deny is deny-once's text: every untold end's words, the oldest first, a
  // blank line between, then the closing words once, clearing them all; or
  // undefined with none. The log counts them and never says their words.
  deny() {
    if (this.untold.length === 0) return undefined
    const text = [...this.untold.map((e) => e.words), this.closing].join("\n\n")
    this.log("ends_told", { ends: this.untold.length })
    this.untold = []
    return text
  }
}
