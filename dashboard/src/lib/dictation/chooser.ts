/**
 * Opens the list of dictation's languages from any composer's microphone menu:
 * one dialog for the page, drawn by `app/LanguageChooserHost.tsx`, because the
 * menu that asks for it is gone once its row is pressed.
 */
type Listener = () => void;

let show: Listener | null = null;

/** The host's own way to be asked; answers how to take it back. */
export function onLanguageChooser(listener: Listener): () => void {
  show = listener;
  return () => {
    if (show === listener) show = null;
  };
}

export function openLanguageChooser(): void {
  show?.();
}
