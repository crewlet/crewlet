/**
 * Which language this browser dictates in: the browser's own first, then every
 * other this node has, each under its own name and found by that or its English
 * one. A language not here yet says how much its first use loads.
 */
import { useMemo, useState } from "react";
import { Button, Combobox, type ComboboxOption } from "@crewlethq/ui";
import { Modal } from "~/components/Modal.tsx";
import type { DictationLanguage, DictationOffer } from "~/contract/dictation.ts";
import {
  chooseLanguage,
  dictationLanguage,
  ordered,
  type Spoken,
} from "~/lib/dictation/languages.ts";
import { dictationOffer, loadedFiles } from "~/lib/dictation/offer.ts";
import { useRest } from "~/lib/useRest.ts";

const megabytes = (bytes: number) => `${Math.max(1, Math.round(bytes / 1e6))} MB`;

/** What a language's first use loads, with what every language needs; 0 once it is here. */
function toLoad(offer: DictationOffer, loaded: ReadonlySet<string>, code: string): number {
  const pack = offer.packs.find((p) => p.languages.includes(code));
  const shared = [offer.module, offer.relaxed_module];
  // One of the two builds is loaded, whichever this browser runs.
  const files = shared.some((f) => loaded.has(f.path))
    ? [offer.voice_detector, pack]
    : [offer.module, offer.voice_detector, pack];
  return files.reduce((sum, f) => sum + (f && !loaded.has(f.path) ? f.size : 0), 0);
}

const plain = (text: string) => text.normalize("NFKD").replace(/\p{M}/gu, "").toLocaleLowerCase();

const finds = (typed: string) => {
  const term = plain(typed.trim());
  return (l: Spoken) => [l.own, l.english, l.code].some((name) => plain(name).includes(term));
};

export default function LanguageChooser({ onClose }: { onClose: () => void }) {
  const read = useRest("dictation-languages", async () => {
    const [offer, loaded] = await Promise.all([dictationOffer(), loadedFiles()]);
    return { offer, loaded };
  });
  const [typed, setTyped] = useState("");
  const languages = useMemo(
    () => (read.data ? ordered(read.data.offer.packs.flatMap((p) => p.languages)) : []),
    [read.data],
  );
  const chosen = dictationLanguage(languages.map((l) => l.code))?.code;
  const options = languages.filter(finds(typed)).map((l): ComboboxOption => {
    const bytes = read.data ? toLoad(read.data.offer, read.data.loaded, l.code) : 0;
    const facts = [
      l.own === l.english ? "" : l.english,
      bytes > 0 ? `loads ${megabytes(bytes)} the first time` : "",
    ].filter(Boolean);
    return {
      value: l.code,
      label: <bdi lang={l.tag}>{l.own}</bdi>,
      hint: facts.length > 0 ? facts.join(" · ") : undefined,
    };
  });
  const empty = read.error
    ? `Could not read the languages (${read.error})`
    : read.data
      ? `No language matches “${typed.trim()}”`
      : "Reading the languages…";
  return (
    <Modal
      open
      onClose={onClose}
      title="Dictation language"
      subtitle="What you say is turned into text in this browser. Your voice never leaves your computer."
      footer={<Button onClick={onClose}>Cancel</Button>}
    >
      <Combobox
        inline
        rows={8}
        // The dialog goes with the choice: a press let go over the page would press what is there.
        commitOn="click"
        label="Languages"
        aria-label="Find a language"
        placeholder="Find a language"
        autoFocus
        value={typed}
        onValueChange={setTyped}
        options={options}
        chosen={chosen}
        emptyMessage={empty}
        onCommit={(option) => {
          chooseLanguage(option.value as DictationLanguage);
          onClose();
        }}
      />
    </Modal>
  );
}
