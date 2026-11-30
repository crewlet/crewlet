/**
 * A control a setup plan points at, ringed by the kit's FieldSpotlight while
 * the plan's spotlight names it (`app/assistant/spotlight.ts`), and brought
 * into view (and focus, for a hand-off) once per request.
 */

import { useEffect, useRef, type ReactNode } from "react";
import { FieldSpotlight, type FieldSpotlightHandle } from "@crewlethq/ui";
import type { Spotlight } from "~/app/assistant/spotlight.ts";

export function Spotlit({
  spot,
  inline = false,
  children,
}: {
  spot: Spotlight;
  inline?: boolean;
  children: ReactNode;
}) {
  const ref = useRef<FieldSpotlightHandle>(null);
  const shown = useRef(0);
  useEffect(() => {
    if (shown.current === spot.seq) return;
    shown.current = spot.seq;
    ref.current?.reveal({ focus: spot.focus });
  }, [spot]);
  return (
    // AN INLINE CONTROL IS NARROWER than a field's label, which never wraps.
    <FieldSpotlight
      ref={ref}
      label={inline ? "Ask Crewlet" : spot.label}
      tone={spot.tone}
      pulse={spot.pulse}
      inline={inline}
    >
      {children}
    </FieldSpotlight>
  );
}
