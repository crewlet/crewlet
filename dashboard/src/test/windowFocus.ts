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
