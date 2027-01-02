/**
 * Dictation for every composer: the recognizer in the browser first, the
 * browser's own on-device recognition after it, and the mic held with the reason
 * where neither can work. Only the button is in the entry; the transport and its
 * worker load on the first press.
 */
import { useEffect, useMemo, useState } from "react";
import {
  webSpeechLocalTransport,
  type DictationSource,
  type DictationTransport,
} from "@crewlethq/ui";
import type { DictationReason } from "~/contract/dictation.ts";
import type { ViewerDictation } from "~/protocol/index.ts";
import { useViewer } from "~/lib/viewer.ts";
import { openLanguageChooser } from "./chooser.ts";
import { dictationLanguage, useDictationLanguage } from "./languages.ts";

/** The node's last word on dictation, read at the press. */
let node: ViewerDictation | undefined;

/** Whether this browser can run the recognizer at all, in a language there is a pack for. */
function canRecognise(): boolean {
  return (
    typeof window !== "undefined" &&
    window.isSecureContext &&
    typeof AudioWorkletNode !== "undefined" &&
    typeof Worker !== "undefined" &&
    typeof WebAssembly !== "undefined" &&
    typeof DecompressionStream !== "undefined" &&
    dictationLanguage() !== undefined
  );
}

// Unknown is worth a try: the routes refuse what the viewer has not said.
const offered = () => node?.available !== false;

/** The recognizer's route, its code fetched on the first press. */
function recognizerTransport(): DictationTransport {
  let route: DictationTransport | null = null;
  // A cancel while the code loads must not leave a session behind it.
  let epoch = 0;
  const load = async () => {
    if (route) return route;
    const [{ createTransport }, { pcmCapture }, { dictationOffer }, { startRecognizer }] =
      await Promise.all([
        import("./transport.ts"),
        import("./audio.ts"),
        import("./offer.ts"),
        import("~/lib/workerAddress.ts"),
      ]);
    return (route ??= createTransport({
      available: offered,
      offer: dictationOffer,
      language: (codes) => dictationLanguage(codes)?.code,
      worker: startRecognizer,
      capture: pcmCapture,
    }));
  };
  return {
    picksDevice: false,
    available: () => offered() && canRecognise(),
    async start(deviceId, events, stream) {
      const mine = ++epoch;
      const loaded = await load();
      if (mine === epoch) await loaded.start(deviceId, events, stream);
    },
    switchStream: (stream, deviceId) => route?.switchStream?.(stream, deviceId),
    flush: () => route?.flush() ?? Promise.resolve(),
    cancel() {
      epoch++;
      route?.cancel();
    },
  };
}

const RECOGNIZER = recognizerTransport();

/** Why the mic is held, in the node's reason's words. */
export const DICTATION_HELD: Record<DictationReason, string> = {
  disabled: "Dictation is turned off on this server",
  files_unavailable: "This server could not load its speech files",
};

/** Why it is held where none of the browser's languages is one dictation knows. */
export const DICTATION_NO_LANGUAGE = "Choose the language you speak first";

/** Where an administrator reads how to turn dictation on or repair it. */
export const DICTATION_GUIDE = "https://docs.crewlet.com/engine/latest/guides/dictation/";

const LABELS = { unavailable: "Dictation is not available right now" };

/**
 * Whether the browser has on-device recognition to stand in, from the API's
 * presence alone: asking it (`available()`) is the press's, as in the kit,
 * and a headless renderer has been seen to crash on the question.
 */
function browserRecognises(): boolean {
  if (typeof window === "undefined") return false;
  const w = window as unknown as Record<
    string,
    { available?: unknown; prototype?: object } | undefined
  >;
  const recognition = w.SpeechRecognition ?? w.webkitSpeechRecognition;
  return (
    typeof recognition?.available === "function" &&
    "processLocally" in (recognition.prototype ?? {})
  );
}

/**
 * The `dictation` every composer passes: one value per viewer answer and
 * language. The one row at the foot of the microphone's menu chooses the
 * language, or is an administrator's way to the guide where the node is why
 * dictation can't work.
 */
export function useDictation(): DictationSource {
  const viewer = useViewer();
  const language = useDictationLanguage();
  const answer = viewer.dictation;
  useEffect(() => {
    node = answer;
  }, [answer]);
  const alone = !browserRecognises();
  const reason =
    answer?.available === false && alone ? (answer.reason ?? "files_unavailable") : undefined;
  const admin = viewer.admin;
  return useMemo<DictationSource>(() => {
    const choose = {
      label: language ? `Language: ${language.english}` : "Choose a language",
      onSelect: openLanguageChooser,
    };
    const guide = {
      label: "How to set up dictation",
      onSelect: () => void window.open(DICTATION_GUIDE, "_blank", "noopener"),
    };
    return {
      transport: [RECOGNIZER, webSpeechLocalTransport(language && { lang: language.tag })],
      labels: LABELS,
      unavailableReason: reason
        ? DICTATION_HELD[reason]
        : language || !alone
          ? undefined
          : DICTATION_NO_LANGUAGE,
      setup: reason ? (admin ? guide : undefined) : choose,
    };
  }, [reason, admin, language, alone]);
}

/** Why a send beside a box waits while the box takes dictation: the kit adds the words on Accept. */
export const DICTATION_OPEN = "Accept or cancel the dictation first.";

/** Why an assistant's change to a box waits while the box takes dictation. */
export const DICTATING =
  "This box is taking dictation. Accept or cancel it, then apply the change.";

/**
 * The `dictation` for a box the assistant can also fill, and what its draft
 * box refuses with while a session runs there: a proposal waits for Accept or
 * Cancel, so dictated words never land beside a change made under them.
 */
export function useDictationBox(): { dictation: DictationSource; refusal: string | null } {
  const base = useDictation();
  const [live, setLive] = useState(false);
  const dictation = useMemo<DictationSource>(() => ({ ...base, onActiveChange: setLive }), [base]);
  return { dictation, refusal: live ? DICTATING : null };
}
