// hit.mjs: what a person's press lands on, and the popup it opens that no
// frame of the page shows, read through the helper's own DevTools sessions:
// the node at the point, found as the browser's mouse finds it, entering each
// out-of-process frame by its owner's content box and that frame's own
// session; a select that draws its options as a popup, read and later set in
// a world of the helper's own, which no script of the page reaches; a date,
// time or colour input's picker; and a middle press's frame, armed in that
// world to cancel its release, where the browser would paste its own
// selection. internal/browser/boxhelper/control's package doc carries the
// argument.

import { send } from "./cdp.mjs"
import { describe } from "./common.mjs"

// FRAMES_MAX is how many frames deep a hit test follows a press: past any
// page's own nesting of real frames, three or four deep at most. Past it the
// press is dispatched as any other.
const FRAMES_MAX = 16

// WORLD is the name of the helper's own world in a frame, which DevTools
// keeps one of per frame and name.
const WORLD = "crewlet-control"

// PICKER is what popup answers for a press that opens a date, time or colour
// input's picker, which the screencast hides while it stays open, taking
// every key (measured on both pins): such a press is refused, picker_hidden.
export const PICKER = Symbol("picker")

// CALENDARS are the input types whose picker opens from the indicator their
// user-agent shadow root draws, which DevTools names by its pseudo attribute
// (INDICATOR). DevTools' hit test answers the indicator's container at its
// point (both pins), so a press is read as on it by its border box.
const CALENDARS = Object.freeze(["date", "time", "datetime-local", "month", "week"])
const INDICATOR = "-webkit-calendar-picker-indicator"

// PARENT is a node's parent as a click's path runs, the browser's flat tree:
// the slot it is assigned to, else its parent, a shadow root's host for the
// root. A script sees a slot only in an open shadow root, so content slotted
// into a closed one is read as its host's.
const PARENT = `(n) => {
  const p = n.assignedSlot ?? n.parentNode
  return p instanceof ShadowRoot ? p.host : p
}`

// OPENS answers which picker a press on an element, or on a pseudo-element
// it draws, which DevTools' hit test answers and resolves to a
// CSSPseudoElement (both pins), opens, as the browser does (measured on both
// pins), and whether it lies in interactive content inside a colour input's
// label, which takes the press: picker "colour" on an enabled colour input,
// read-only or not, and elsewhere in such a label, content slotted into it
// included; "calendar" on an enabled, writable date or time input, whose
// indicator alone opens it; else "". A disabled fieldset disables what it
// holds, as :disabled says.
const OPENS = `function (calendars) {
  const parent = ${PARENT}
  const opens = (input) => {
    if (!(input instanceof HTMLInputElement) || input.matches(":disabled")) return ""
    if (input.type === "color") return "colour"
    return !input.readOnly && calendars.includes(input.type) ? "calendar" : ""
  }
  const at = this instanceof Element ? this : this.element
  if (!(at instanceof Element)) return { picker: "", labelled: false }
  const own = at instanceof HTMLInputElement ? opens(at) : ""
  if (own === "colour") return { picker: own, labelled: false }
  const interactive = "a[href], audio[controls], button, details, embed, iframe, img[usemap], " +
    "input:not([type=hidden]), object[usemap], select, textarea, video[controls]"
  let inside = false
  for (let n = at; n instanceof Element; n = parent(n)) {
    if (n instanceof HTMLLabelElement) {
      const colour = n.control !== null && opens(n.control) === "colour"
      return { picker: own !== "" || inside || !colour ? own : "colour", labelled: colour && inside }
    }
    inside ||= n.matches(interactive)
  }
  return { picker: own, labelled: false }
}`

// LANDS answers whether a left press on pressed, let go on this element,
// opens a colour input's picker: the browser clicks the nearest element of
// the flat tree holding both (measured on both pins).
const LANDS = `function (pressed, calendars) {
  const parent = ${PARENT}
  const opens = ${OPENS}
  const node = (o) => (o instanceof Node ? o : o.element)
  const holding = new Set()
  for (let n = node(pressed); n instanceof Node; n = parent(n)) holding.add(n)
  let common = node(this)
  while (common instanceof Node && !holding.has(common)) common = parent(common)
  return common instanceof Element && opens.call(common, calendars).picker === "colour"
}`

// READ answers a select's options where it draws them as a popup, one
// value, enabled (a disabled one opens nothing), focused as a press would, or
// null: at most most of them, the first of each value within valueBytes, so
// a choice names one option, the rest left out and the select marked cut, and
// each label's first labelUnits UTF-16 units. A disabled optgroup disables its
// options, as :disabled says.
const READ = `function (most, valueBytes, labelUnits) {
  if (this.multiple || this.size > 1 || this.matches(":disabled")) return null
  this.focus()
  const encoder = new TextEncoder()
  const options = []
  const values = new Set()
  let cut = false
  for (const o of this.options) {
    if (options.length === most) { cut = true; break }
    if (encoder.encode(o.value).length > valueBytes || values.has(o.value)) { cut = true; continue }
    values.add(o.value)
    options.push({ value: o.value, label: o.label.slice(0, labelUnits), selected: o.selected, disabled: o.matches(":disabled") })
  }
  return { options, cut }
}`

// CHOOSE sets the select's first option of value, enabled, as the one
// selected, and tells the page as a person's choice does, input bubbling and
// composed and change bubbling alone (HTML's select update notifications, as
// Playwright's selectOption sends them), answering why not: gone from the
// page, or no such option.
const CHOOSE = `function (value) {
  if (!this.isConnected) return "no_select"
  const option = Array.from(this.options).find((o) => o.value === value)
  if (option === undefined || option.matches(":disabled")) return "option_unknown"
  for (const o of this.options) o.selected = o === option
  this.dispatchEvent(new Event("input", { bubbles: true, composed: true }))
  this.dispatchEvent(new Event("change", { bubbles: true }))
  return ""
}`

// UNPASTE has the window of the node it is called on cancel the next trusted
// middle release there, from the helper's world: at such a release in the
// frame holding the focus Chromium on Linux pastes the box's own primary
// selection, whatever its browser last selected, which a person never meant
// to paste (both pins). The page's own listeners still hear the release, a
// link under it still opens a tab, and its auxclick still fires (both pins).
const UNPASTE = `function () {
  const view = (this instanceof Node ? this : this.element).ownerDocument.defaultView
  const unpaste = (e) => {
    if (!e.isTrusted || e.button !== 1) return
    e.preventDefault()
    view.removeEventListener("mouseup", unpaste, true)
  }
  view.addEventListener("mouseup", unpaste, true)
}`

// OWNERS are the nodes a frame is drawn in, which a hit test ends at where the
// point lies on its border or it could not enter the frame.
const OWNERS = new Set(["IFRAME", "FRAME", "OBJECT", "EMBED", "FENCEDFRAME"])

// landing is {on}, the frame whose process draws what a press or a release at
// x, y on record's page lands on, the page's main frame for its own content, or
// {} where that cannot be read, which is logged.
export async function landing(record, x, y, log) {
  if (record.session === undefined) return {}
  const opened = []
  try {
    return { on: drawnBy(await locate(record, record.session, x, y, opened, 0)) }
  } catch (err) {
    log("hit_failed", { error: describe(err) })
    return {}
  } finally {
    for (const session of opened) session.detach().catch(() => {})
  }
}

// drawnBy is landing's on for hit (locate).
function drawnBy(hit) {
  return hit === undefined || OWNERS.has(hit.name) ? undefined : hit.frame
}

// unpaste arms the frame a middle press at x, y on record's page lands in
// (UNPASTE), where the browser sends its release, let go anywhere, as the
// frame the press made the focus's; armed for a press never sent, it waits
// for the next middle release there. It answers {on}, where the press lands, as
// landing does. A point that cannot be read is logged, its press sent as any
// other, as popup reads one.
export async function unpaste(record, x, y, log) {
  if (record.session === undefined) return {}
  const opened = []
  try {
    const hit = await locate(record, record.session, x, y, opened, 0)
    if (hit === undefined) return {}
    const { executionContextId } = await send(hit.session, "Page.createIsolatedWorld", {
      frameId: hit.frameId,
      worldName: WORLD,
    })
    await call(hit.session, hit.node, executionContextId, UNPASTE, [])
    return { on: drawnBy(hit) }
  } catch (err) {
    log("hit_failed", { error: describe(err) })
    return {}
  } finally {
    for (const session of opened) session.detach().catch(() => {})
  }
}

// popup is the popup a left press at x, y on record's page opens that no
// frame of the page shows: a select's, read whole for its offer, {session,
// frameId, node, owned, options, cut}, where owned is a frame's session the
// offer detaches as it goes (drop); PICKER for a date, time or colour input's
// picker; {held, frameId} for interactive content inside a colour input's
// label, held the node pressed, whose release elsewhere in the label opens
// the picker (lands); or undefined where the press opens neither or cannot
// be read; and on, where it lands, as landing answers: {on, opens}.
// bounds is launch.json's control: options, value_bytes and label_chars. A
// point is whole CSS pixels of the viewport, where the mouse is sent.
export async function popup(record, x, y, bounds, log) {
  if (record.session === undefined) return {}
  const opened = []
  let offer
  let on
  try {
    const hit = await locate(record, record.session, x, y, opened, 0)
    if (hit === undefined) return {}
    on = drawnBy(hit)
    if (hit.name !== "SELECT") return { on, opens: await picker(hit) }
    const { executionContextId } = await send(hit.session, "Page.createIsolatedWorld", {
      frameId: hit.frameId,
      worldName: WORLD,
    })
    const read = await call(hit.session, hit.node, executionContextId, READ, [
      bounds.options,
      bounds.value_bytes,
      bounds.label_chars * 2,
    ])
    if (read === null) return { on }
    offer = {
      session: hit.session,
      frameId: hit.frameId,
      node: hit.node,
      owned: hit.session === record.session ? undefined : hit.session,
      options: read.options,
      cut: read.cut,
    }
    return { on, opens: offer }
  } catch (err) {
    log("hit_failed", { error: describe(err) })
    return { on }
  } finally {
    // Every session the hit test opened is let go but the one an offer keeps,
    // a listbox's and a failed read's among them.
    for (const session of opened) if (session !== offer?.owned) session.detach().catch(() => {})
  }
}

// picker is popup's answer for a press at hit on no select: PICKER where it
// opens a date, time or colour input's picker (OPENS), read in the helper's
// world, on a date or time input only where the point lies in its
// indicator's border box, in the frame's viewport, as the box model reads
// it; {held, frameId} where hit lies in interactive content inside a colour
// input's label; else undefined.
async function picker(hit) {
  const { executionContextId } = await send(hit.session, "Page.createIsolatedWorld", {
    frameId: hit.frameId,
    worldName: WORLD,
  })
  const opens = await call(hit.session, hit.node, executionContextId, OPENS, [CALENDARS])
  if (opens.picker === "colour" || (opens.picker === "calendar" && (await onIndicator(hit)))) return PICKER
  return opens.labelled ? { held: hit.node, frameId: hit.frameId } : undefined
}

// onIndicator is whether hit's point lies in the border box of the picker
// indicator its date or time input's own shadow root draws.
async function onIndicator(hit) {
  const { node } = await send(hit.session, "DOM.describeNode", { backendNodeId: hit.node, depth: -1, pierce: true })
  const indicator = find(node, (n) => attribute(n.attributes, "pseudo") === INDICATOR)
  if (indicator === undefined) return false
  const { model } = await send(hit.session, "DOM.getBoxModel", { backendNodeId: indicator.backendNodeId })
  const q = model.border
  const xs = [q[0], q[2], q[4], q[6]]
  const ys = [q[1], q[3], q[5], q[7]]
  return hit.x >= Math.min(...xs) && hit.x < Math.max(...xs) && hit.y >= Math.min(...ys) && hit.y < Math.max(...ys)
}

// lands is where a left press held back at back's point, {x, y, held,
// frameId} as popup answered it, lands let go at to, both points read as
// popup reads one: "moved" where the point holds another node now, "picker"
// where the click the browser sends opens a colour input's picker (LANDS),
// else "", a release in another document clicking nothing. Each read opens
// sessions of its own into frames in another process, so the two points are
// matched by their frame's id, a node's id being its process's. One that
// cannot be read is logged and answered "", as popup answers a press it
// cannot read.
export async function lands(record, back, to, log) {
  if (record.session === undefined) return ""
  const opened = []
  try {
    const press = await locate(record, record.session, back.x, back.y, opened, 0)
    if (press === undefined || press.node !== back.held || press.frameId !== back.frameId) return "moved"
    const release = await locate(record, record.session, to.x, to.y, opened, 0)
    if (release === undefined || release.frameId !== press.frameId) return ""
    const { executionContextId } = await send(release.session, "Page.createIsolatedWorld", {
      frameId: release.frameId,
      worldName: WORLD,
    })
    const opens = await call(release.session, release.node, executionContextId, LANDS, [CALENDARS], [press.node])
    return opens ? "picker" : ""
  } catch (err) {
    log("hit_failed", { error: describe(err) })
    return ""
  } finally {
    for (const session of opened) session.detach().catch(() => {})
  }
}

// attribute is the value of attributes' name, DevTools' list of names and
// values in turn, or "".
function attribute(attributes, name) {
  for (let i = 0; i + 1 < (attributes?.length ?? 0); i += 2) if (attributes[i] === name) return attributes[i + 1]
  return ""
}

// find is the first node under node, a DevTools node with its children and
// shadow roots, that match holds, or undefined.
function find(node, match) {
  if (match(node)) return node
  for (const n of [...(node.shadowRoots ?? []), ...(node.children ?? [])]) {
    const found = find(n, match)
    if (found !== undefined) return found
  }
  return undefined
}

// choose sets the offered select's value, in the helper's world of its
// frame, answering the refusal: no_select where it is gone, option_unknown
// where its first option of value is gone or disabled.
export async function choose(offer, value) {
  try {
    const { executionContextId } = await send(offer.session, "Page.createIsolatedWorld", {
      frameId: offer.frameId,
      worldName: WORLD,
    })
    const why = await call(offer.session, offer.node, executionContextId, CHOOSE, [value])
    return why === "" ? undefined : why
  } catch {
    return "no_select"
  }
}

// drop lets go of what an offer holds: a frame's session of its own.
export function drop(offer) {
  offer?.owned?.detach().catch(() => {})
}

// locate is the node a press at x, y lands on in frame, session's: {session,
// frame, frameId, node, name, x, y}, frameId that of the frame in frame's
// process that holds it, x and y the point the mouse lands on in frame's
// viewport. The browser's hit test reads whole pixels of the
// document, so the point is read at its ceiling, where the mouse lands, the
// frame's scroll added; a frame drawn in another process is entered at the
// point's place in its owner's content box, at the box's pixel-snapped
// origin, or scaled where the owner is transformed. A point on an owner's
// border or padding is the owner's, as the mouse's is.
async function locate(record, session, x, y, opened, depth, frame = record.page.mainFrame()) {
  const { cssLayoutViewport: viewport } = await send(session, "Page.getLayoutMetrics")
  const px = Math.round(Math.ceil(x) + viewport.pageX)
  const py = Math.round(Math.ceil(y) + viewport.pageY)
  const at = await send(session, "DOM.getNodeForLocation", { x: px, y: py })
  const { node } = await send(session, "DOM.describeNode", { backendNodeId: at.backendNodeId })
  const hit = {
    session,
    frame,
    frameId: at.frameId,
    node: at.backendNodeId,
    name: node.nodeName,
    x: px - viewport.pageX,
    y: py - viewport.pageY,
  }
  if ((node.nodeName !== "IFRAME" && node.nodeName !== "FRAME") || node.frameId === undefined) return hit
  if (depth >= FRAMES_MAX) return undefined
  const { model } = await send(session, "DOM.getBoxModel", { backendNodeId: at.backendNodeId })
  const q = model.content
  const xs = [q[0], q[2], q[4], q[6]]
  const ys = [q[1], q[3], q[5], q[7]]
  if (x < Math.min(...xs) || x >= Math.max(...xs) || y < Math.min(...ys) || y >= Math.max(...ys)) return hit
  const inner = await frameSession(record, node.frameId, opened)
  if (inner === undefined) return hit
  const { cssLayoutViewport: v } = await send(inner.session, "Page.getLayoutMetrics")
  const width = Math.max(...xs) - Math.min(...xs)
  const height = Math.max(...ys) - Math.min(...ys)
  const scaled = Math.abs(width - v.clientWidth) > 1 || Math.abs(height - v.clientHeight) > 1
  const fx = scaled ? ((x - Math.min(...xs)) * v.clientWidth) / width : x - Math.round(q[0])
  const fy = scaled ? ((y - Math.min(...ys)) * v.clientHeight) / height : y - Math.round(q[1])
  return locate(record, inner.session, fx, fy, opened, depth + 1, inner.frame)
}

// frameSession is the out-of-process frame whose id is frameId, {frame,
// session}, found among the page's frames by each one's own frame tree: a frame
// drawn in its page's process has no session of its own, and the hit test
// already entered it. All are asked at once, so one that hangs holds up no press
// but one on itself. The session is kept in opened, as is each that has yet to
// answer.
async function frameSession(record, frameId, opened) {
  const context = record.page.context()
  let found
  const read = async (frame) => {
    const session = await context.newCDPSession(frame)
    if (found === undefined) opened.push(session)
    const { frameTree } = found === undefined ? await send(session, "Page.getFrameTree") : {}
    if (frameTree?.frame.id === frameId) return (found = { frame, session })
    session.detach().catch(() => {})
    throw new Error("the session of another frame")
  }
  const main = record.page.mainFrame()
  return Promise.any(record.page.frames().filter((frame) => frame !== main).map(read)).catch(() => undefined)
}

// call is fn called on node in the world of executionContextId, given each
// of nodes' handles in that world and then args, answered by value; every
// handle is released after.
async function call(session, node, executionContextId, fn, args, nodes = []) {
  const objects = []
  try {
    for (const backendNodeId of [node, ...nodes]) {
      const { object } = await send(session, "DOM.resolveNode", { backendNodeId, executionContextId })
      objects.push(object)
    }
    const { result, exceptionDetails } = await send(session, "Runtime.callFunctionOn", {
      functionDeclaration: fn,
      objectId: objects[0].objectId,
      arguments: [...objects.slice(1).map((o) => ({ objectId: o.objectId })), ...args.map((value) => ({ value }))],
      returnByValue: true,
    })
    if (exceptionDetails !== undefined) throw new Error("the helper's own function threw in the page")
    return result.value
  } finally {
    for (const o of objects) send(session, "Runtime.releaseObject", { objectId: o.objectId }).catch(() => {})
  }
}
