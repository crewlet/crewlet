/**
 * The dialog that chooses dictation's language, for every composer of the page:
 * its code loads when somebody first opens it.
 */
import { lazy, Suspense, useEffect, useState } from "react";
import { onLanguageChooser } from "~/lib/dictation/chooser.ts";

const LanguageChooser = lazy(() => import("./LanguageChooser.tsx"));

export function LanguageChooserHost() {
  const [open, setOpen] = useState(false);
  useEffect(() => onLanguageChooser(() => setOpen(true)), []);
  if (!open) return null;
  return (
    <Suspense fallback={null}>
      <LanguageChooser onClose={() => setOpen(false)} />
    </Suspense>
  );
}
