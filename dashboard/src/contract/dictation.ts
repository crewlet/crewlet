/**
 * Dictation's words, held to `internal/speech` and `internal/api/dictation` by
 * the latter's `TestTheDashboardReadsDictationInTheEnginesWords`.
 */

/** Why this node hands out no recognizer (`speech.Reason`), on the viewer's `dictation`. */
export type DictationReason = "disabled" | "files_unavailable";

/** One file of the recognizer: a path whose name carries its digest, and its bytes. */
export interface DictationFile {
  path: string;
  size: number;
}

/** One language pack, and the languages it recognises. */
export interface DictationPack extends DictationFile {
  languages: string[];
}

/** What `GET /dictation/languages` answers: what every language needs, and the packs. */
export interface DictationOffer {
  module: DictationFile;
  relaxed_module: DictationFile;
  voice_detector: DictationFile;
  packs: DictationPack[];
}

/** Where that is asked. */
export const DICTATION_LANGUAGES_PATH = "/dictation/languages";

/**
 * Where the engine serves the recognizer's worker (`lib/dictation/recognizer.js`),
 * unhashed: the page's Trusted Types policy names it, and it alone is served with
 * the right to compile WebAssembly.
 */
export const RECOGNIZER_URL = "/static/dashboard/recognizer.js";

/** Every language a pack recognises, by the recognizer's own code for it. */
export type DictationLanguage =
  | "en-US"
  | "en-CA"
  | "en-GB"
  | "en-AU"
  | "ru"
  | "uk"
  | "es"
  | "it"
  | "pt"
  | "fr"
  | "de"
  | "pl"
  | "cs"
  | "sk"
  | "nl"
  | "sv"
  | "no-Bokmål"
  | "no-Nynorsk"
  | "da"
  | "is"
  | "af"
  | "ro"
  | "sq"
  | "hu"
  | "fi"
  | "et"
  | "el"
  | "bg"
  | "sr"
  | "sr-Latn"
  | "hr"
  | "bs"
  | "sl"
  | "mk"
  | "be"
  | "lt"
  | "lv"
  | "hi"
  | "hi-Deva"
  | "mr"
  | "mr-Deva"
  | "ur"
  | "bn"
  | "gu"
  | "pa"
  | "si"
  | "or"
  | "as"
  | "ta"
  | "te"
  | "kn"
  | "ml"
  | "zh-Hans"
  | "zh-Hant"
  | "ja"
  | "ja-Hira"
  | "ja-Kana"
  | "yue"
  | "ko"
  | "ar"
  | "ar-EG"
  | "ar-Levantine"
  | "ar-Gulf"
  | "ar-IQ"
  | "ar-MA"
  | "ar-DZ"
  | "ar-TN"
  | "ar-LY"
  | "ar-SD"
  | "ar-YE"
  | "ar-MR"
  | "fa"
  | "am"
  | "ku-Kurmanji"
  | "ku-Sorani"
  | "he"
  | "id"
  | "ms"
  | "vi"
  | "th"
  | "lo"
  | "my"
  | "km"
  | "tr"
  | "az"
  | "uz-Latn"
  | "uz-Latin-Russian"
  | "uz-Cyrl"
  | "kk"
  | "ky"
  | "tg"
  | "tk"
  | "mn"
  | "tt"
  | "ba"
  | "ka"
  | "hy";
