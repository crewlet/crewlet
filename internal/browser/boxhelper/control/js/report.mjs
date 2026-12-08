// report.mjs: a person's hold as the box reports it once it ends
// (internal/browser's HoldReport), under an id of its own: the origins any
// tab's main frame committed to while it lived, the tabs opened and closed
// then, how many calls of the model it refused and whether it cut one off.
// Fed by the live view's page registry (pages.mjs's observe), and fitted to
// control.report_bytes, tabs leaving from the end into more, so the hub reads
// it whole. internal/browser/boxhelper/control's package doc carries the
// argument.

import { randomBytes } from "node:crypto"

import { originOf, titleOf } from "./state.mjs"

// SCHEME is an address's scheme and its colon, which stands for an origin
// past control.origin_bytes.
const SCHEME = /^[A-Za-z][A-Za-z0-9+.-]*:/

// Report is one hold's report as it gathers, for epoch, its id drawn as it
// begins, so the hub takes a post of it repeated after its answer was lost
// once, and a hold of the epoch placed again after it lapsed reports apart.
// bounds is config.json's control: report_origins, the most origins it names;
// origin_bytes, the most one takes; report_tabs, the most tabs it names each
// way; and report_bytes, the most the whole takes. titleChars is
// state.title_chars, the most a tab's title takes, as a state reads one.
export class Report {
  constructor({ bounds, titleChars, epoch }) {
    this.bounds = bounds
    this.titleChars = titleChars
    this.epoch = epoch
    this.id = randomBytes(8).toString("hex")
    this.origins = []
    // opened is each page added while the hold lived, the first report_tabs,
    // and the tab it was as it closed, undefined while it is open; closed is
    // each tab as it closed, the first report_tabs; more counts those past
    // them each way, so a page opening windows in a loop costs no more.
    this.opened = new Map()
    this.closed = []
    this.more = 0
    this.refused = 0
    this.cut = false
  }

  // committed is a main frame committing url: its origin, if new, among the
  // first report_origins.
  committed(url) {
    const origin = this.originOf(url)
    if (this.origins.length < this.bounds.report_origins && !this.origins.includes(origin)) this.origins.push(origin)
  }

  // open is a page added: a tab opened, kept among the first report_tabs or
  // counted.
  open(record) {
    if (this.opened.size < this.bounds.report_tabs) this.opened.set(record, undefined)
    else this.more += 1
  }

  // close is a page that closed, the tab it was as it closed: kept among the
  // first report_tabs closed or counted, and as the opened tab it was.
  close(record) {
    const kept = this.closed.length < this.bounds.report_tabs
    if (!kept) this.more += 1
    if (!kept && !this.opened.has(record)) return
    const tab = this.tabOf(record)
    if (kept) this.closed.push(tab)
    if (this.opened.has(record)) this.opened.set(record, tab)
  }

  // tabOf is record's page as a report names a tab: its id, its title as a
  // state reads one, and its address's origin.
  tabOf(record) {
    return {
      id: record.id,
      title: titleOf(record.title, this.titleChars).title,
      origin: this.originOf(record.page.url()),
    }
  }

  // originOf is url's origin, or its scheme and a colon where it has none or
  // one past origin_bytes.
  originOf(url) {
    const origin = originOf(String(url ?? ""))
    if (Buffer.byteLength(origin) <= this.bounds.origin_bytes) return origin
    return SCHEME.exec(origin)?.[0] ?? ""
  }

  // done is the report as the box sends it once the hold has ended: an
  // opened tab as it now is, or as it closed; report_tabs each way, the rest
  // counted in more; and tabs leaving from the end into more, closed first,
  // until the whole fits report_bytes.
  done() {
    const report = {
      t: "hold_report",
      v: 1,
      epoch: this.epoch,
      id: this.id,
      origins: this.origins,
      tabs_opened: [...this.opened].map(([record, gone]) => gone ?? this.tabOf(record)),
      tabs_closed: [...this.closed],
      more: this.more,
      model_refused: this.refused,
      cut: this.cut,
    }
    while (Buffer.byteLength(JSON.stringify(report)) > this.bounds.report_bytes) {
      const from = report.tabs_closed.length > 0 ? report.tabs_closed : report.tabs_opened
      if (from.length === 0) break
      from.pop()
      report.more += 1
    }
    return report
  }
}
