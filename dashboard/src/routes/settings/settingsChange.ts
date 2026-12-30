/**
 * What the two reviews of a change of settings have in common: a node's own
 * (`NodeSettingsReview`) and the whole fleet's (`FleetSettingReview`).
 */

import type { ChangeGroup, ChangeListRow } from "@crewlethq/ui";
import { useEffect, useState } from "react";
import type { NodeSettingMove } from "~/contract/nodeSettings.ts";
import { DOCS_PAGE, docsHref } from "~/lib/docsSite.ts";
import { settingCard, settingLabel, settingWords } from "~/lib/nodeSettings.ts";
import { useRest } from "~/lib/useRest.ts";
import { RestError } from "~/protocol/index.ts";
import { refusedBy, type Refused } from "./NodeOrders.tsx";

/** The settings aren't the ones that a request named any more. */
const movedOn = (err: unknown) => err instanceof RestError && err.code === "version_moved";

/**
 * A change that is asked for first as a check, and made once somebody has
 * looked at what that says. Both name what it is made from, by `tag`, which
 * for settings is their version (`If-Match`): WHERE THOSE MOVED they are read
 * again and the change is checked again, so nothing is made that nobody has
 * looked at.
 */
export function useCheckedChange<T>({
  tag,
  how = "",
  ask,
  reread,
}: {
  tag: string;
  /** What else the check depends on: another one is another check. */
  how?: string;
  /** Asks for the change, or for a check of it. */
  ask: (check: boolean, signal?: AbortSignal) => Promise<T>;
  /** Reads the settings again, where they aren't the ones that `tag` names any more. */
  reread: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  /** Why it wasn't made, of the settings as they were read then: of others it says nothing. */
  const [unmade, setUnmade] = useState<{ tag: string; err: unknown } | null>(null);
  const check = useRest(`${tag} ${how}`, (signal) => ask(true, signal), {
    refetchOnReconnect: false,
  });

  // THE CHECK SAYS THAT THE SETTINGS MOVED: they are read again, and what they are by then is
  // checked. `asked` is the tag for which that was done and brought no other.
  const stale = movedOn(check.error);
  const [asked, setAsked] = useState("");
  useEffect(() => {
    if (stale) void reread().finally(() => setAsked(tag));
  }, [stale, reread, tag]);

  /** Makes it, and answers what came of that: null where it wasn't made, and [err] says why. */
  async function make(): Promise<T | null> {
    setBusy(true);
    setUnmade(null);
    try {
      return await ask(false);
    } catch (err) {
      if (movedOn(err)) await reread();
      setUnmade({ tag, err });
      return null;
    } finally {
      setBusy(false);
    }
  }

  const checking = check.loading || (stale && asked !== tag);
  return {
    /** What it would do, null until that is known and where it is refused. */
    checked: check.data,
    checking,
    busy,
    /** Why it wasn't made, or wouldn't be. */
    err: unmade?.tag === tag ? unmade.err : checking ? null : check.error,
    /** That is of the change itself, and not of a check, which makes nothing whatever came of it. */
    tried: unmade?.tag === tag,
    make,
    /** Lets go of why it wasn't made, to look at the check again. */
    again: () => setUnmade(null),
  };
}

/** The setting that a line of the engine's starts with, and a page of the docs that one names. */
const SETTING_FIRST = /^[a-z_]+(?:\.[a-z0-9_]+)+(?=[ :])/gm;
const docsPage = new RegExp(DOCS_PAGE, "g");

/**
 * Why a change isn't taken, each setting by its name on the page and a page of
 * the docs as a link. `lost` is what to do where no answer came at all.
 */
export function refusedChange(err: unknown, lost?: string): Refused {
  const refused = refusedBy(err, lost);
  const words = refused.words
    .replace(SETTING_FIRST, (path) => settingLabel(path))
    .replace(docsPage, (page) => `[its page](${docsHref(page)})`);
  return { ...refused, words };
}

/**
 * The settings as they move, by the card of the page that each is on. `was` is
 * what one that nobody gave had all the same, undefined where that isn't
 * known, and `none` what is said of one that nobody gives any more.
 */
export function moveGroups(
  moves: readonly NodeSettingMove[],
  was: (path: string) => unknown,
  none: string,
): ChangeGroup[] {
  const cards = new Map<string, ChangeListRow[]>();
  for (const { path, before = was(path), after } of moves) {
    const label = settingLabel(path);
    const from = before === undefined ? undefined : settingWords(path, before);
    const to = after === undefined ? none : settingWords(path, after);
    const card = settingCard(path);
    cards.set(card, [
      ...(cards.get(card) ?? []),
      // ONE SET TO WHAT IT HAD ALL THE SAME moves from nothing.
      from === undefined || from === to
        ? { kind: "added", label, to }
        : { kind: "changed", label, from, to },
    ]);
  }
  return [...cards].map(([card, rows]) => ({ key: card, subject: card, subjectText: card, rows }));
}
