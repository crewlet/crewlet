// state.mjs: the box's state of its browser, as the hub reads one: its boot,
// a rev that rises with every document the boot makes, what the browser is
// doing, its tabs, each address without a user name or password, each title
// without control characters, and the control's fields beside them, its hold
// and what pages ask (each dialog, the popup select offered, and the file
// chooser, of a tab it lists), the whole fitted to its byte bound in the
// contract's order, the select's options from the last, dialogs' messages
// from the last dialog, then addresses to origins and then titles, from the
// last tab, measured as the bytes the relay will post.
// internal/browser/boxhelper/live's package doc carries the argument.

// RUNNING is what the browser is doing, by the supervisor's state: a state
// is made only while it is one of these.
export const RUNNING = Object.freeze({ ready: "running", restarting: "restarting", crashed_out: "crashed_out" })

// States makes the documents of one box, rev counted per boot. bounds is
// launch.json's state, and control its control, whose dialogs, dialog_chars
// and default_chars bound the dialogs a document lists, and label_chars a
// select's labels.
export class States {
  constructor(bounds, control) {
    this.bounds = bounds
    this.control = control
    this.boot = undefined
    this.rev = 0
  }

  // make is the next document of boot, running and tabs ({title, url,
  // front, loading, crashed, id}, in order), and fields, the control's: its
  // hold, and the dialogs ({id, tab, type, message, default}, the page in
  // view's first, each word as its page wrote it), select ({id, tab, cut,
  // options: [{value, label, selected, disabled}]}, at most control.options of
  // them, each value within control.value_bytes) and file chooser ({tab,
  // multiple}) pages ask, each listed only where the document lists its tab;
  // fitted.
  make(boot, running, tabs, fields = {}) {
    if (boot !== this.boot) {
      this.boot = boot
      this.rev = 0
    }
    this.rev += 1
    const listed = tabs.slice(0, this.bounds.max_tabs)
    const front = tabs.find((tab) => tab.front)
    if (front !== undefined && !listed.includes(front)) listed[listed.length - 1] = front
    const { dialogs, select, file_chooser: chooser, ...rest } = fields
    const doc = {
      v: 1,
      boot,
      rev: this.rev,
      running,
      tabs: listed.map((tab) => ({
        id: tab.id,
        ...titleOf(tab.title, this.bounds.title_chars),
        ...addressOf(tab.url, this.bounds.url_bytes),
        front: tab.front,
        loading: tab.loading,
        crashed: tab.crashed,
      })),
      ...rest,
    }
    const named = new Set(listed.map((tab) => tab.id))
    if (dialogs !== undefined) doc.dialogs = dialogsOf(dialogs, named, this.control)
    if (select !== undefined && named.has(select.tab)) doc.select = selectOf(select, this.control)
    if (chooser !== undefined && named.has(chooser.tab)) {
      doc.file_chooser = { tab: chooser.tab, multiple: chooser.multiple }
    }
    return fit(doc, this.bounds.max_bytes)
  }
}

// dialogsOf is dialogs as a document lists them: those of a tab it names, the
// first bounds.dialogs, each message its first bounds.dialog_chars code points
// (messageOf), and each default its first bounds.default_chars (defaultOf).
function dialogsOf(dialogs, named, bounds) {
  return dialogs
    .filter((d) => named.has(d.tab))
    .slice(0, bounds.dialogs)
    .map((d) => ({
      id: d.id,
      tab: d.tab,
      type: d.type,
      ...messageOf(d.message, bounds.dialog_chars),
      default: defaultOf(d.default, bounds.default_chars),
    }))
}

// selectOf is the popup select offered as a document lists it, which takes
// one value, as a select drawing its options as a popup does: each label as
// a title reads (titleOf), its first bounds.label_chars code points; each
// value as the page wrote it, which a choice names exactly.
function selectOf(select, bounds) {
  return {
    id: select.id,
    tab: select.tab,
    cut: select.cut,
    options: select.options.map((o) => ({
      value: o.value,
      label: titleOf(o.label, bounds.label_chars).title,
      selected: o.selected,
      disabled: o.disabled,
    })),
  }
}

// LINE_CONTROLS are the C0 and C1 controls and DEL but the line feed and the
// tab, which a dialog's message loses, its lines kept, and which no text a
// person commits holds (internal/browser/boxhelper/control).
export const LINE_CONTROLS = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/gu

// messageOf is text as a dialog's message: its first chars code points, well
// formed, its lines kept and its other controls stripped, and whether more
// followed.
function messageOf(text, chars) {
  const { start, more } = leading(text, chars)
  return { message: start.toWellFormed().replace(LINE_CONTROLS, ""), cut: more }
}

// defaultOf is text as a prompt's default: its first chars code points, well
// formed, its controls stripped.
function defaultOf(text, chars) {
  return leading(text, chars).start.toWellFormed().replace(CONTROLS, "")
}

// leading is text's first chars code points, read no further, and whether
// more follow. A page writes a prompt's default as long as it likes, which no
// Chromium bounds, so a dialog's words cost each state their bounds, controls
// counted, never the page's length.
function leading(text, chars) {
  const points = []
  for (const point of text ?? "") {
    if (points.length === chars) return { start: points.join(""), more: true }
    points.push(point)
  }
  return { start: points.join(""), more: false }
}

// CONTROLS are C0 and C1 control characters and DEL, which a title loses
// before it is counted, and a prompt's default as it is read.
const CONTROLS = /[\u0000-\u001f\u007f-\u009f]/gu

// titleOf is text as a tab's title: well formed, its controls stripped, cut
// to chars code points, and whether it was cut.
export function titleOf(text, chars) {
  const points = [...String(text ?? "").toWellFormed().replace(CONTROLS, "")]
  if (points.length <= chars) return { title: points.join(""), title_cut: false }
  return { title: points.slice(0, chars).join(""), title_cut: true }
}

// AUTHORITY is the authority of an address as the hub reads one, by its
// bytes (internal/browser's carriesUser): what follows the scheme's // up to
// a path, a query or a fragment, through any scheme that wraps the address
// (view-source:, blob:). A user name or password is what precedes its last @.
const AUTHORITY = /^(?:[A-Za-z][A-Za-z0-9+.-]*:)+\/\/([^/?#]*)/

// WRAPPED is an address as its wrapping schemes, each with its colon, and the
// address they wrap, which names its own scheme and authority.
const WRAPPED = /^((?:[A-Za-z][A-Za-z0-9+.-]*:)*?)([A-Za-z][A-Za-z0-9+.-]*:\/\/[\s\S]*)$/

// carriesUser is whether address names a user to the hub's reader, whether
// or not the rest of it parses.
export function carriesUser(address) {
  const m = AUTHORITY.exec(address)
  return m !== null && m[1].includes("@")
}

// addressOf is url as a tab's address: no user name or password, and past
// bytes its origin, or its scheme and a colon where it has none, cut.
export function addressOf(url, bytes) {
  let address = String(url ?? "").toWellFormed()
  if (carriesUser(address)) address = withoutUser(address)
  if (Buffer.byteLength(address) <= bytes) return { url: address, url_cut: false }
  return { url: originOf(address), url_cut: true }
}

// withoutUser is address with its user name and password gone, whatever
// schemes wrap it, which stay in front of the address they wrap; or the
// wrapped address's origin where the URL parser leaves the hub's reader one.
function withoutUser(address) {
  const [, wrapping, wrapped] = WRAPPED.exec(address) ?? [address, "", address]
  try {
    const u = new URL(wrapped)
    u.username = ""
    u.password = ""
    if (!carriesUser(u.href)) return wrapping + u.href
  } catch {
    // Not a URL the parser reads: its scheme alone.
  }
  return wrapping + originOf(wrapped)
}

// originOf is address's origin, or its scheme and a colon where the URL
// parser gives it none: an opaque origin's, or one carrying a user.
export function originOf(address) {
  try {
    const u = new URL(address)
    if (u.origin !== "null" && !carriesUser(u.origin)) return u.origin
    return u.protocol
  } catch {
    const scheme = /^[A-Za-z][A-Za-z0-9+.-]*:/.exec(address)
    return scheme === null ? "" : scheme[0]
  }
}

// posted is how many bytes doc takes as the relay posts it.
export function posted(doc) {
  return Buffer.byteLength(JSON.stringify(doc))
}

// fit is doc within bytes: the select's options, from the last, left out,
// marking it cut, then each dialog's message, from the last dialog, cut by
// what it is over, then each address, from the last tab, replaced by its
// origin, then each title, from the last tab, cut by what it is over, until it
// fits. Origins and empty titles of the most tabs, beside the most dialogs
// with no message and a select of no option, fit far inside the bound.
export function fit(doc, bytes) {
  let over = posted(doc) - bytes
  const options = doc.select?.options ?? []
  while (options.length > 0 && over > 0) {
    over -= Buffer.byteLength(JSON.stringify(options.pop())) + (options.length > 0 ? 1 : 0)
    doc.select.cut = true
  }
  over = posted(doc) - bytes
  const dialogs = doc.dialogs ?? []
  for (let i = dialogs.length - 1; i >= 0 && over > 0; i--) {
    const short = shortened(dialogs[i].message, over)
    if (!short.cut) continue
    dialogs[i].message = short.text
    dialogs[i].cut = true
    over = short.over
  }
  over = posted(doc) - bytes
  for (let i = doc.tabs.length - 1; i >= 0 && over > 0; i--) {
    const tab = doc.tabs[i]
    if (tab.url_cut) continue
    const origin = originOf(tab.url)
    if (origin === tab.url) continue
    over -= jsonBytes(tab.url) - jsonBytes(origin)
    tab.url = origin
    tab.url_cut = true
  }
  over = posted(doc) - bytes
  for (let i = doc.tabs.length - 1; i >= 0 && over > 0; i--) {
    const short = shortened(doc.tabs[i].title, over)
    if (!short.cut) continue
    doc.tabs[i].title = short.text
    doc.tabs[i].title_cut = true
    over = short.over
  }
  return doc
}

// shortened is text cut by code points from its end until it takes over
// fewer bytes as a JSON string, or none are left: the text, whether it was
// cut, and what is still over.
function shortened(text, over) {
  const points = [...text]
  let cut = points.length
  while (cut > 0 && over > 0) {
    cut -= 1
    over -= jsonBytes(points[cut]) - 2
  }
  return { text: points.slice(0, cut).join(""), cut: cut !== points.length, over }
}

// jsonBytes is how many bytes text takes as a JSON string, quotes included.
function jsonBytes(text) {
  return Buffer.byteLength(JSON.stringify(text))
}
