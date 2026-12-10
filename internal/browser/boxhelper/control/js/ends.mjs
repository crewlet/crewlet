// ends.mjs: what the model is told of a person's holds that ended. Every end
// the model was not told of is kept, one an epoch of a job, in the engine's
// words with the tabs its holds' reports name, at most control.untold of
// them, the newest; the first browser call after them is answered with all of
// them, their tabs, each page's words fenced, and words.closing once
// (deny-once), which clears them. A told record, the engine's word that a
// run's wait told the model of an end, drops that end, or keeps it from being
// recorded where it comes first. Untold ends are the supervisor's, not a
// job's: the next job's model works in the browser a person left.
// internal/browser/boxhelper/control's package doc carries the argument.

// ENDED_KEYS are the keys an ended record declares: its type and version,
// the epoch it ended and the engine's words for how.
const ENDED_KEYS = new Set(["t", "v", "epoch", "words"])

// TOLD_KEYS are the keys a told record declares: its type and version, and
// the epoch whose end the model was told of.
const TOLD_KEYS = new Set(["t", "v", "epoch"])

// Ends is one supervisor's untold ends. bounds is launch.json's control:
// untold, the most ends kept; words_bytes, the most an end's words may take;
// and report_tabs, the most tabs told each way. words is config.json's: the
// engine's words that close what the model is told of the ends, and those it
// tells their tabs in.
export class Ends {
  constructor({ bounds, words, log }) {
    this.bounds = bounds
    this.words = words
    this.log = log
    // untold is each end the model was not told of, {job, epoch, words,
    // tabs}, in the order the ends came, a job's by epoch; tabs are its
    // holds' reports', {opened, closed, more}, where its holds ended here.
    this.untold = []
    // came is the newest epochs whose ended came, at most control.untold:
    // an ended applies once an epoch, and a repeat changes nothing.
    this.came = []
    // told is the newest epochs whose told came, at most control.untold: an
    // end of one of them is never recorded, the model told of it already.
    this.told = []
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

  // checkTold is why h, a told record, is none this box takes, or undefined:
  // an epoch of at least 1, and no key this build does not declare.
  checkTold(h) {
    if (Object.keys(h).some((key) => !TOLD_KEYS.has(key))) return "bad_told"
    if (!Number.isInteger(h.epoch) || h.epoch < 1) return "bad_told"
    return undefined
  }

  // ended takes the engine's words for job's epoch, answering whether they
  // are the first for it. The epoch's untold end takes them; where it has
  // none, its end told already in the hold's own words or never placed here,
  // one is kept with them, so the engine's account still reaches the model,
  // unless a told of the epoch came first.
  ended(job, epoch, words) {
    if (this.came.some((e) => e.job === job && e.epoch === epoch)) return false
    this.came.push({ job, epoch })
    if (this.came.length > this.bounds.untold) this.came.shift()
    if (this.wasTold(job, epoch)) return true
    const end = this.untold.find((e) => e.job === job && e.epoch === epoch)
    if (end !== undefined) end.words = words
    else this.keep({ job, epoch, words })
    return true
  }

  // toldOf takes the engine's word that the model was told how job's epoch
  // ended: its untold end is dropped, and an end of it that comes later, its
  // ended overtaken or its hold still live here, records nothing. Once an
  // epoch; the log says whether an end was dropped.
  toldOf(job, epoch) {
    if (this.wasTold(job, epoch)) return
    this.told.push({ job, epoch })
    if (this.told.length > this.bounds.untold) this.told.shift()
    const before = this.untold.length
    this.untold = this.untold.filter((e) => e.job !== job || e.epoch !== epoch)
    this.log("wait_told", { epoch, dropped: this.untold.length < before })
  }

  // wasTold is whether a told of job's epoch came.
  wasTold(job, epoch) {
    return this.told.some((e) => e.job === job && e.epoch === epoch)
  }

  // held is a hold of job's epoch that ended here, lost the hold's own words
  // for an end the box never heard, and tabs its report's: kept with them
  // unless the epoch has an untold end, its hold placed again after it
  // lapsed, whose tabs then take these beside their own; nothing for an
  // epoch a told came for.
  held(job, epoch, lost, tabs) {
    if (this.wasTold(job, epoch)) return
    const end = this.untold.find((e) => e.job === job && e.epoch === epoch)
    if (end !== undefined) end.tabs = this.joined(end.tabs, tabs)
    else this.keep({ job, epoch, words: lost, tabs })
  }

  // joined is two holds' tabs of one epoch as one, as the seat's holder
  // merges their reports: each way the first report_tabs, the rest counted
  // with both counts; either alone where the other is undefined.
  joined(a, b) {
    if (a === undefined || b === undefined) return a ?? b
    const most = this.bounds.report_tabs
    const opened = [...a.opened, ...b.opened]
    const closed = [...a.closed, ...b.closed]
    const more = a.more + b.more + Math.max(0, opened.length - most) + Math.max(0, closed.length - most)
    return { opened: opened.slice(0, most), closed: closed.slice(0, most), more }
  }

  // keep places end after every untold end before it, a job's by epoch, and
  // keeps the newest control.untold.
  keep(end) {
    let at = this.untold.length
    while (at > 0 && this.untold[at - 1].job === end.job && this.untold[at - 1].epoch > end.epoch) at -= 1
    this.untold.splice(at, 0, end)
    if (this.untold.length > this.bounds.untold) this.untold.splice(0, this.untold.length - this.bounds.untold)
  }

  // deny is deny-once's text for call, a model's call of a browser tool:
  // every untold end's words, the oldest first, a blank line between, then
  // their tabs, then the closing words once, clearing them all; or undefined
  // with none. The log counts them and never says their words.
  deny(call) {
    if (this.untold.length === 0) return undefined
    const told = this.untold.map((e) => e.words)
    const tabs = this.tabs(call)
    if (tabs.lines > 0) told.push(tabs.text)
    const text = [...told, this.words.closing].join("\n\n")
    this.log("ends_told", { ends: this.untold.length, tabs: tabs.lines })
    this.untold = []
    return text
  }

  // tabs is how the untold ends' tabs are told: words.tabs, then a line for
  // each of the first report_tabs opened and closed across them, its title
  // and origin, a page's words, inside call's own fence, and words.more
  // counting the rest; lines 0 where none was opened or closed.
  tabs(call) {
    const most = this.bounds.report_tabs
    const opened = this.untold.flatMap((e) => e.tabs?.opened ?? [])
    const closed = this.untold.flatMap((e) => e.tabs?.closed ?? [])
    let more = Math.max(0, opened.length - most) + Math.max(0, closed.length - most)
    for (const e of this.untold) more += e.tabs?.more ?? 0
    const line = (label, tab) => `- ${label}: ${call.fence(`${tab.title} (${tab.origin})`)}`
    const lines = [
      ...opened.slice(0, most).map((tab) => line(this.words.opened, tab)),
      ...closed.slice(0, most).map((tab) => line(this.words.closed, tab)),
    ]
    if (more > 0) lines.push(this.words.more.replace("%d", String(more)))
    return { lines: lines.length, text: [this.words.tabs, ...lines].join("\n") }
  }
}
