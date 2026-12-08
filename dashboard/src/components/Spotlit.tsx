/**
 * A control a plan points at, ringed by the kit's FieldSpotlight while the
 * plan's spotlight names it (`app/assistant/spotlight.ts`), and revealed once
 * per request: a setup form's field by its form, any screen's by its label.
 */

import { useEffect, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { FieldSpotlight, type FieldSpotlightHandle } from "@crewlethq/ui";
import { clearRing, useNamedSpotlight, type Spotlight } from "~/app/assistant/spotlight.ts";
import { fieldsNamed, sectionsNamed } from "~/app/assistant/fields.ts";
import { useIsCurrent } from "~/app/router.tsx";
import { screenScroller } from "~/lib/scroller.ts";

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

/** Where a field is drawn in the screen's scroller, which it scrolls with. */
interface Box {
  top: number;
  left: number;
  width: number;
  height: number;
}

const NOWHERE: readonly string[] = [];

/**
 * The fields a ring by label names, on the screen it was set for, each ringed
 * in the scroller beside it: no screen draws anything of its own. Leaving that
 * screen takes the ring off; one set before the screen came waits for it.
 */
export function SpotlitFields() {
  const spot = useNamedSpotlight();
  const here = useIsCurrent(spot?.path ?? NOWHERE) && spot !== null;
  const [boxes, setBoxes] = useState<readonly Box[]>([]);
  const drawn = useRef(0);
  const first = useRef<FieldSpotlightHandle>(null);

  useEffect(() => {
    if (spot === null) return;
    if (here) drawn.current = spot.seq;
    else if (drawn.current === spot.seq) clearRing(spot.seq);
  }, [spot, here]);

  useEffect(() => {
    const main = screenScroller();
    if (!here || main === null) {
      setBoxes([]);
      return;
    }
    let frame = 0;
    const measure = () => {
      frame = 0;
      const at = main.getBoundingClientRect();
      // A CHANGE WITH NO FIELD ON ITS SCREEN rings the section that shows it.
      const fields = fieldsNamed(main, spot.names);
      const shown = fields.length > 0 ? fields : sectionsNamed(main, spot.names);
      const next = shown.map((el) => {
        const r = el.getBoundingClientRect();
        return {
          top: r.top - at.top + main.scrollTop,
          left: r.left - at.left + main.scrollLeft,
          width: r.width,
          height: r.height,
        };
      });
      setBoxes((was) => (sameBoxes(was, next) ? was : next));
    };
    // THE SCREEN READS AGAIN after the change it shows, so its fields are
    // found as they are drawn, and moved with what moves them.
    const later = () => {
      if (frame === 0) frame = requestAnimationFrame(measure);
    };
    const drawing = new MutationObserver(later);
    drawing.observe(main, { childList: true, subtree: true });
    const sizing = new ResizeObserver(later);
    sizing.observe(main);
    measure();
    return () => {
      drawing.disconnect();
      sizing.disconnect();
      cancelAnimationFrame(frame);
    };
  }, [spot, here]);

  // BROUGHT INTO VIEW ONCE per request, when its first field is drawn.
  const revealed = useRef(0);
  useEffect(() => {
    if (spot === null || boxes.length === 0 || revealed.current === spot.seq) return;
    revealed.current = spot.seq;
    first.current?.reveal({ focus: false });
  }, [spot, boxes]);

  const main = screenScroller();
  if (!here || main === null || boxes.length === 0) return null;
  return createPortal(
    boxes.map((box, i) => (
      <FieldSpotlight
        key={i}
        ref={i === 0 ? first : undefined}
        aria-hidden="true"
        style={{ ...box, position: "absolute", pointerEvents: "none" }}
        label={spot.label}
        tone={spot.tone}
        pulse={spot.pulse}
      >
        {null}
      </FieldSpotlight>
    )),
    main,
  );
}

function sameBoxes(a: readonly Box[], b: readonly Box[]): boolean {
  return (
    a.length === b.length &&
    a.every(
      (x, i) =>
        x.top === b[i]!.top &&
        x.left === b[i]!.left &&
        x.width === b[i]!.width &&
        x.height === b[i]!.height,
    )
  );
}
