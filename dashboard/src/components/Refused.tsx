/**
 * WHY A PRESS CAME TO NOTHING: what a dialog hands over as its `outcome`
 * (`components/Modal.tsx`), in one look and under one name, which the check over the source
 * knows (`app/source.test.ts`).
 *
 * NOTHING WHILE THERE ARE NO WORDS, so a dialog hands it over as it is. IT INTERRUPTS
 * (`role="alert"`), because nothing else on the screen moves: until it is heard, the press
 * seems to have done nothing, and is made again.
 */

import type { ReactNode } from "react";
import { Callout } from "@crewlethq/ui";

export function Refused({
  variant = "danger",
  title,
  action,
  children,
}: {
  /** A warning where it may have been done after all, or where the reader has a way past it. */
  variant?: "danger" | "warning";
  title?: ReactNode;
  /** The way on, such as a Reload. */
  action?: ReactNode;
  children: ReactNode;
}) {
  return children ? (
    <Callout variant={variant} role="alert" title={title} action={action}>
      {children}
    </Callout>
  ) : null;
}
