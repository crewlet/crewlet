/**
 * The window losing focus, as a browser reports it (another app or window in
 * front, the browser's own address bar): the focused element blurs and
 * focuses out with nothing related, then the window blurs, and the document
 * keeps that element as its active element, to give focus back on return.
 * jsdom moves no focus for an event dispatched to it, so these events are
 * that blur exactly: real Chromium fires the same, in this order.
 */
export function blurWindow(): void {
  const held = document.activeElement;
  if (held instanceof HTMLElement && held !== document.body) {
    held.dispatchEvent(new FocusEvent("blur", { relatedTarget: null }));
    held.dispatchEvent(new FocusEvent("focusout", { bubbles: true, relatedTarget: null }));
  }
  window.dispatchEvent(new FocusEvent("blur"));
}

/**
 * The browser letting go, while another window is in front, of a control a
 * commit hid, disabled or made inert: Chromium moves focus to the body a
 * frame later and fires no blur, nor anything else the page hears. jsdom
 * moves no focus for a commit, nor blurs a control it counts unable to hold
 * focus, so this moves focus to a stand-in and takes the stand-in away, with
 * every focus event kept from the page.
 */
export function dropFocusBehind(): void {
  const keep = (event: Event) => event.stopImmediatePropagation();
  const kinds = ["blur", "focusout", "focus", "focusin"] as const;
  for (const kind of kinds) window.addEventListener(kind, keep, true);
  const standIn = document.createElement("span");
  standIn.tabIndex = -1;
  document.body.append(standIn);
  try {
    standIn.focus();
    standIn.remove();
  } finally {
    for (const kind of kinds) window.removeEventListener(kind, keep, true);
  }
}

/** The window coming back to the front, as a browser reports it: focus on the window. */
export function focusWindow(): void {
  window.dispatchEvent(new FocusEvent("focus"));
}
