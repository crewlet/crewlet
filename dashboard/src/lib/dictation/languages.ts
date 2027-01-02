/**
 * The languages dictation knows, and the one this browser dictates in: the
 * person's own choice, else the first of the browser's languages that there is
 * a pack for. Kept in the browser, because it is about who sits at it.
 */
import { useSyncExternalStore } from "react";
import type { DictationLanguage } from "~/contract/dictation.ts";
import { collator } from "~/lib/formatters.ts";
import { STORAGE_KEYS } from "~/lib/storage.ts";

/**
 * Each language by the recognizer's code: its BCP 47 tag, its own name, its
 * English name. WRITTEN OUT, not asked of the browser: several browsers have no
 * names in the smaller languages, and a code such as `ar-Gulf` is no tag.
 */
const NAMES: Record<DictationLanguage, readonly [tag: string, own: string, english: string]> = {
  "en-US": ["en-US", "English (US)", "English (US)"],
  "en-CA": ["en-CA", "English (Canada)", "English (Canada)"],
  "en-GB": ["en-GB", "English (UK)", "English (UK)"],
  "en-AU": ["en-AU", "English (Australia)", "English (Australia)"],
  ru: ["ru", "Русский", "Russian"],
  uk: ["uk", "Українська", "Ukrainian"],
  es: ["es", "Español", "Spanish"],
  it: ["it", "Italiano", "Italian"],
  pt: ["pt", "Português", "Portuguese"],
  fr: ["fr", "Français", "French"],
  de: ["de", "Deutsch", "German"],
  pl: ["pl", "Polski", "Polish"],
  cs: ["cs", "Čeština", "Czech"],
  sk: ["sk", "Slovenčina", "Slovak"],
  nl: ["nl", "Nederlands", "Dutch"],
  sv: ["sv", "Svenska", "Swedish"],
  "no-Bokmål": ["nb", "Norsk bokmål", "Norwegian Bokmål"],
  "no-Nynorsk": ["nn", "Norsk nynorsk", "Norwegian Nynorsk"],
  da: ["da", "Dansk", "Danish"],
  is: ["is", "Íslenska", "Icelandic"],
  af: ["af", "Afrikaans", "Afrikaans"],
  ro: ["ro", "Română", "Romanian"],
  sq: ["sq", "Shqip", "Albanian"],
  hu: ["hu", "Magyar", "Hungarian"],
  fi: ["fi", "Suomi", "Finnish"],
  et: ["et", "Eesti", "Estonian"],
  el: ["el", "Ελληνικά", "Greek"],
  bg: ["bg", "Български", "Bulgarian"],
  sr: ["sr", "Српски", "Serbian"],
  "sr-Latn": ["sr-Latn", "Srpski (latinica)", "Serbian (Latin)"],
  hr: ["hr", "Hrvatski", "Croatian"],
  bs: ["bs", "Bosanski", "Bosnian"],
  sl: ["sl", "Slovenščina", "Slovenian"],
  mk: ["mk", "Македонски", "Macedonian"],
  be: ["be", "Беларуская", "Belarusian"],
  lt: ["lt", "Lietuvių", "Lithuanian"],
  lv: ["lv", "Latviešu", "Latvian"],
  hi: ["hi", "हिन्दी", "Hindi"],
  "hi-Deva": ["hi-Deva", "हिन्दी (केवल देवनागरी)", "Hindi (Devanagari only)"],
  mr: ["mr", "मराठी", "Marathi"],
  "mr-Deva": ["mr-Deva", "मराठी (फक्त देवनागरी)", "Marathi (Devanagari only)"],
  ur: ["ur", "اردو", "Urdu"],
  bn: ["bn", "বাংলা", "Bengali"],
  gu: ["gu", "ગુજરાતી", "Gujarati"],
  pa: ["pa", "ਪੰਜਾਬੀ", "Punjabi"],
  si: ["si", "සිංහල", "Sinhala"],
  or: ["or", "ଓଡ଼ିଆ", "Odia"],
  as: ["as", "অসমীয়া", "Assamese"],
  ta: ["ta", "தமிழ்", "Tamil"],
  te: ["te", "తెలుగు", "Telugu"],
  kn: ["kn", "ಕನ್ನಡ", "Kannada"],
  ml: ["ml", "മലയാളം", "Malayalam"],
  "zh-Hans": ["zh-Hans", "中文（简体）", "Chinese (Simplified)"],
  "zh-Hant": ["zh-Hant", "中文（繁體）", "Chinese (Traditional)"],
  ja: ["ja", "日本語", "Japanese"],
  "ja-Hira": ["ja-Hira", "日本語 (ひらがな)", "Japanese (Hiragana)"],
  "ja-Kana": ["ja-Kana", "日本語 (カタカナ)", "Japanese (Katakana)"],
  yue: ["yue", "粵語", "Cantonese"],
  ko: ["ko", "한국어", "Korean"],
  ar: ["ar", "العربية", "Arabic"],
  "ar-EG": ["ar-EG", "العربية (مصر)", "Arabic (Egypt)"],
  "ar-Levantine": ["ar", "العربية (الشام)", "Arabic (Levantine)"],
  "ar-Gulf": ["ar", "العربية (الخليج)", "Arabic (Gulf)"],
  "ar-IQ": ["ar-IQ", "العربية (العراق)", "Arabic (Iraq)"],
  "ar-MA": ["ar-MA", "العربية (المغرب)", "Arabic (Morocco)"],
  "ar-DZ": ["ar-DZ", "العربية (الجزائر)", "Arabic (Algeria)"],
  "ar-TN": ["ar-TN", "العربية (تونس)", "Arabic (Tunisia)"],
  "ar-LY": ["ar-LY", "العربية (ليبيا)", "Arabic (Libya)"],
  "ar-SD": ["ar-SD", "العربية (السودان)", "Arabic (Sudan)"],
  "ar-YE": ["ar-YE", "العربية (اليمن)", "Arabic (Yemen)"],
  "ar-MR": ["ar-MR", "العربية (موريتانيا)", "Arabic (Mauritania)"],
  fa: ["fa", "فارسی", "Persian"],
  am: ["am", "አማርኛ", "Amharic"],
  "ku-Kurmanji": ["ku", "Kurdî (kurmancî)", "Kurdish (Kurmanji)"],
  "ku-Sorani": ["ckb", "کوردیی ناوەندی", "Kurdish (Sorani)"],
  he: ["he", "עברית", "Hebrew"],
  id: ["id", "Bahasa Indonesia", "Indonesian"],
  ms: ["ms", "Bahasa Melayu", "Malay"],
  vi: ["vi", "Tiếng Việt", "Vietnamese"],
  th: ["th", "ไทย", "Thai"],
  lo: ["lo", "ລາວ", "Lao"],
  my: ["my", "မြန်မာ", "Burmese"],
  km: ["km", "ភាសាខ្មែរ", "Khmer"],
  tr: ["tr", "Türkçe", "Turkish"],
  az: ["az", "Azərbaycan dili", "Azerbaijani"],
  "uz-Latn": ["uz-Latn", "O‘zbek (lotin)", "Uzbek (Latin)"],
  "uz-Latin-Russian": [
    "uz-Latn",
    "O‘zbek (lotin, ruscha so‘zlar kirillda)",
    "Uzbek (Latin, Russian words in Cyrillic)",
  ],
  "uz-Cyrl": ["uz-Cyrl", "Ўзбекча (кирилл)", "Uzbek (Cyrillic)"],
  kk: ["kk", "Қазақ тілі", "Kazakh"],
  ky: ["ky", "Кыргызча", "Kyrgyz"],
  tg: ["tg", "Тоҷикӣ", "Tajik"],
  tk: ["tk", "Türkmen dili", "Turkmen"],
  mn: ["mn", "Монгол", "Mongolian"],
  tt: ["tt", "Татарча", "Tatar"],
  ba: ["ba", "Башҡортса", "Bashkir"],
  ka: ["ka", "ქართული", "Georgian"],
  hy: ["hy", "Հայերեն", "Armenian"],
};

/** A language as a person is shown it. */
export interface Spoken {
  code: DictationLanguage;
  /** What a browser's own recognition calls it. */
  tag: string;
  own: string;
  english: string;
}

const LANGUAGES: readonly Spoken[] = (
  Object.entries(NAMES) as [DictationLanguage, (typeof NAMES)[DictationLanguage]][]
).map(([code, [tag, own, english]]) => ({ code, tag, own, english }));

const isLanguage = (code: string): code is DictationLanguage => Object.hasOwn(NAMES, code);

/** The language a code names, or undefined for one this build has no name for. */
export const spoken = (code: string): Spoken | undefined =>
  isLanguage(code) ? LANGUAGES.find((l) => l.code === code) : undefined;

/** A tag's language and the script it is written in, said or not. */
function written(tag: string): { language: string; script?: string; region?: string } | null {
  try {
    const { language, script } = new Intl.Locale(tag).maximize();
    const region = new Intl.Locale(tag).region;
    // `no` is a tag of its own for what is nearly always Bokmål.
    return { language: language === "no" ? "nb" : language, script, region };
  } catch {
    return null;
  }
}

/** The language among `from` that somebody whose browser says `tag` speaks. */
function match(tag: string, from: readonly Spoken[]): Spoken | undefined {
  const exact = from.find((l) => l.tag.toLowerCase() === tag.toLowerCase());
  if (exact) return exact;
  const want = written(tag);
  if (!want) return undefined;
  // English outside the four countries named is spelled the British way.
  const british = want.language === "en" && want.region !== undefined;
  return (
    (british ? from.find((l) => l.code === "en-GB") : undefined) ??
    from.find((l) => {
      const has = written(l.tag);
      return has?.language === want.language && has.script === want.script;
    })
  );
}

const ofBrowser = (from: readonly Spoken[]): Spoken[] => {
  const tags = typeof navigator === "undefined" ? [] : (navigator.languages ?? []);
  return [...new Set(tags.flatMap((tag) => match(tag, from) ?? []))];
};

/**
 * The languages among `codes`, the browser's own first and the rest by their
 * English names, each once.
 */
export function ordered(codes: readonly string[]): Spoken[] {
  const from = codes.flatMap((code) => spoken(code) ?? []);
  const first = ofBrowser(from);
  const rest = from.filter((l) => !first.includes(l));
  return [...first, ...rest.sort((a, b) => collator("en", {}).compare(a.english, b.english))];
}

const KEY = STORAGE_KEYS.dictationLanguage;
const listeners = new Set<() => void>();
/** The choice where the browser keeps nothing. */
let held: string | null = null;

function chosen(): string | null {
  try {
    return localStorage.getItem(KEY) ?? held;
  } catch {
    return held;
  }
}

/** Keeps the person's choice, for every box of this browser. */
export function chooseLanguage(code: DictationLanguage): void {
  held = code;
  try {
    localStorage.setItem(KEY, code);
  } catch {
    // A private window keeps it for the page alone.
  }
  for (const listener of listeners) listener();
}

/**
 * The language dictation is in: the choice, else the first of the browser's that
 * `codes` has, every known one where the node has not said which it has.
 */
export function dictationLanguage(codes?: readonly string[]): Spoken | undefined {
  const choice = spoken(chosen() ?? "");
  if (choice) return choice;
  return ofBrowser(codes ? codes.flatMap((code) => spoken(code) ?? []) : LANGUAGES)[0];
}

function onChoice(listener: () => void): () => void {
  listeners.add(listener);
  // Another tab's choice is this browser's too.
  window.addEventListener("storage", listener);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", listener);
  };
}

/** [dictationLanguage], drawn again when it is chosen. */
export function useDictationLanguage(): Spoken | undefined {
  return useSyncExternalStore(onChoice, () => dictationLanguage());
}
