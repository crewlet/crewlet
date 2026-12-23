// cdp.mjs: every DevTools command the live view and a person's control send,
// with the parameters each may give, and every event read, as a table: send
// and on refuse a call off it, so what the helper asks a browser is what the
// suite holds to each pinned Chromium's own description.
// internal/browser/boxhelper/live's package doc carries the argument.

// SENDS is every command the live view and a person's control send, with
// every parameter each may give it.
export const SENDS = Object.freeze({
  "Page.enable": Object.freeze([]),
  "Page.startScreencast": Object.freeze(["format", "quality", "maxWidth", "maxHeight", "everyNthFrame"]),
  "Page.stopScreencast": Object.freeze([]),
  "Page.screencastFrameAck": Object.freeze(["sessionId"]),
  "Page.getLayoutMetrics": Object.freeze([]),
  "Page.captureScreenshot": Object.freeze(["format", "quality", "clip", "captureBeyondViewport"]),
  "Target.getTargetInfo": Object.freeze([]),
  "Target.getTargets": Object.freeze(["filter"]),
  // A person's control's (internal/browser/boxhelper/control): the hit test,
  // a date or time input's own shadow root read whole for its picker's
  // indicator, a frame's session found by its frame tree, its own world in a
  // frame, and the guard's descent to the focused field, its objects in one
  // group.
  "DOM.getNodeForLocation": Object.freeze(["x", "y"]),
  "DOM.describeNode": Object.freeze(["backendNodeId", "objectId", "depth", "pierce"]),
  "DOM.getBoxModel": Object.freeze(["backendNodeId"]),
  "DOM.resolveNode": Object.freeze(["backendNodeId", "executionContextId", "objectGroup"]),
  "Page.getFrameTree": Object.freeze([]),
  "Page.createIsolatedWorld": Object.freeze(["frameId", "worldName"]),
  "Runtime.evaluate": Object.freeze(["expression", "contextId", "returnByValue", "objectGroup"]),
  "Runtime.callFunctionOn": Object.freeze([
    "functionDeclaration",
    "objectId",
    "arguments",
    "returnByValue",
    "objectGroup",
  ]),
  "Runtime.releaseObject": Object.freeze(["objectId"]),
  "Runtime.releaseObjectGroup": Object.freeze(["objectGroup"]),
})

// READS is every event the live view reads.
export const READS = Object.freeze([
  "Page.screencastFrame",
  "Page.frameResized",
  "Page.frameNavigated",
  "Page.frameStartedLoading",
  "Page.frameStoppedLoading",
])

// OffTable is a call the table does not list, refused before it reaches a
// browser.
export class OffTable extends Error {}

// send is session's answer to method with params, once the table lists the
// method and each parameter; a call off it throws OffTable and sends nothing.
export async function send(session, method, params = {}) {
  if (!Object.hasOwn(SENDS, method)) throw new OffTable(`the live view sends no ${method}: SENDS lists every command`)
  for (const key of Object.keys(params)) {
    if (!SENDS[method].includes(key)) throw new OffTable(`the live view gives ${method} no ${key}: SENDS lists each`)
  }
  return session.send(method, params)
}

// on hands listener each event of session's the table reads, and answers
// the function that stops it; an event off the table throws OffTable.
export function on(session, event, listener) {
  if (!READS.includes(event)) throw new OffTable(`the live view reads no ${event}: READS lists every event`)
  session.on(event, listener)
  return () => session.off(event, listener)
}
