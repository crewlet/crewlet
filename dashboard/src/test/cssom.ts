/**
 * `value` as an inline style reads `property` back: through the CSSOM, which
 * serializes as a browser does (`minmax(0, 1fr)` reads `minmax(0px, 1fr)`, a
 * number keeps six significant digits). A suite compares what a component
 * wrote with what it meant through this, so both sides took the same path.
 */
export function asWritten(property: string, value: string): string {
  const probe = document.createElement("div");
  probe.style.setProperty(property, value);
  return probe.style.getPropertyValue(property);
}
