// hit.mjs: what a person's press lands on, and the popup select it opens,
// read through the helper's own DevTools sessions: the node at the point,
// found as the browser's mouse finds it, entering each out-of-process frame
// by its owner's content box and that frame's own session; and a select that
// draws its options as a popup, which no frame of the page shows, read and
// later set in a world of the helper's own, which no script of the page
// reaches. internal/browser/boxhelper/control's package doc carries the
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

// popup is the popup select a left press at x, y on record's page lands on,
// read whole for its offer, or undefined where it lands on anything else or
// cannot be read: {session, frameId, node, owned, options, cut}, where owned
// is a frame's session the offer detaches as it goes (drop). bounds is
// launch.json's control: options, value_bytes and label_chars. A point is
// whole CSS pixels of the viewport, where the mouse is sent.
export async function popup(record, x, y, bounds, log) {
  if (record.session === undefined) return undefined
  const opened = []
  let offer
  try {
    const hit = await locate(record, record.session, x, y, opened, 0)
    if (hit?.name !== "SELECT") return undefined
    const { executionContextId } = await send(hit.session, "Page.createIsolatedWorld", {
      frameId: hit.frameId,
      worldName: WORLD,
    })
    const read = await call(hit.session, hit.node, executionContextId, READ, [
      bounds.options,
      bounds.value_bytes,
      bounds.label_chars * 2,
    ])
    if (read === null) return undefined
    offer = {
      session: hit.session,
      frameId: hit.frameId,
      node: hit.node,
      owned: hit.session === record.session ? undefined : hit.session,
      options: read.options,
      cut: read.cut,
    }
    return offer
  } catch (err) {
    log("hit_failed", { error: describe(err) })
    return undefined
  } finally {
    // Every session the hit test opened is let go but the one an offer keeps,
    // a listbox's and a failed read's among them.
    for (const session of opened) if (session !== offer?.owned) session.detach().catch(() => {})
  }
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

// locate is the node a press at x, y lands on in session's frame: {session,
// frameId, node, name}. The browser's hit test reads whole pixels of the
// document, so the point is read at its ceiling, where the mouse lands, the
// frame's scroll added; a frame drawn in another process is entered at the
// point's place in its owner's content box, at the box's pixel-snapped
// origin, or scaled where the owner is transformed. A point on an owner's
// border or padding is the owner's, as the mouse's is.
async function locate(record, session, x, y, opened, depth) {
  const { cssLayoutViewport: viewport } = await send(session, "Page.getLayoutMetrics")
  const at = await send(session, "DOM.getNodeForLocation", {
    x: Math.round(Math.ceil(x) + viewport.pageX),
    y: Math.round(Math.ceil(y) + viewport.pageY),
  })
  const { node } = await send(session, "DOM.describeNode", { backendNodeId: at.backendNodeId })
  const hit = { session, frameId: at.frameId, node: at.backendNodeId, name: node.nodeName }
  if ((node.nodeName !== "IFRAME" && node.nodeName !== "FRAME") || node.frameId === undefined) return hit
  if (depth >= FRAMES_MAX) return undefined
  const { model } = await send(session, "DOM.getBoxModel", { backendNodeId: at.backendNodeId })
  const q = model.content
  const xs = [q[0], q[2], q[4], q[6]]
  const ys = [q[1], q[3], q[5], q[7]]
  if (x < Math.min(...xs) || x >= Math.max(...xs) || y < Math.min(...ys) || y >= Math.max(...ys)) return hit
  const inner = await frameSession(record, node.frameId, opened)
  if (inner === undefined) return hit
  const { cssLayoutViewport: v } = await send(inner, "Page.getLayoutMetrics")
  const width = Math.max(...xs) - Math.min(...xs)
  const height = Math.max(...ys) - Math.min(...ys)
  const scaled = Math.abs(width - v.clientWidth) > 1 || Math.abs(height - v.clientHeight) > 1
  const fx = scaled ? ((x - Math.min(...xs)) * v.clientWidth) / width : x - Math.round(q[0])
  const fy = scaled ? ((y - Math.min(...ys)) * v.clientHeight) / height : y - Math.round(q[1])
  return locate(record, inner, fx, fy, opened, depth + 1)
}

// frameSession is a session of the out-of-process frame whose id is frameId,
// found among the page's frames by each one's own frame tree: a frame drawn
// in its page's process has no session of its own, and the hit test already
// entered it. Each session opened is kept in opened.
async function frameSession(record, frameId, opened) {
  const context = record.page.context()
  for (const frame of record.page.frames()) {
    if (frame === record.page.mainFrame()) continue
    let session
    try {
      session = await context.newCDPSession(frame)
    } catch {
      continue
    }
    opened.push(session)
    const { frameTree } = await send(session, "Page.getFrameTree")
    if (frameTree.frame.id === frameId) return session
  }
  return undefined
}

// call is fn called on node in the world of executionContextId, with args,
// answered by value; the node's handle in that world is released after.
async function call(session, node, executionContextId, fn, args) {
  const { object } = await send(session, "DOM.resolveNode", { backendNodeId: node, executionContextId })
  try {
    const { result, exceptionDetails } = await send(session, "Runtime.callFunctionOn", {
      functionDeclaration: fn,
      objectId: object.objectId,
      arguments: args.map((value) => ({ value })),
      returnByValue: true,
    })
    if (exceptionDetails !== undefined) throw new Error("the helper's own function threw in the page")
    return result.value
  } finally {
    send(session, "Runtime.releaseObject", { objectId: object.objectId }).catch(() => {})
  }
}
