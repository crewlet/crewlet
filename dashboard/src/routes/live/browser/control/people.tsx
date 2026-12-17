/**
 * Who has a seat's browser and who else watches it, by the names this page
 * knows them by: the engine names the holder and each watcher by a seat's
 * handle, or by the login of a credential bound to none, and a person is told
 * neither where the chart has a name.
 */

import { useMemo } from "react";

import { loginKind, loginWords } from "~/lib/login.ts";
import { handleLabel, useSeatBadgeOf, type SeatBadge } from "~/lib/seats.ts";
import { useViewer } from "~/lib/viewer.ts";
import { SeatAvatar } from "~/ui/SeatAvatar.tsx";
import { Said } from "./Said.tsx";
import type { Sentence } from "./words.ts";

/** Somebody as the controls draw them: what they are called, and their face. */
export interface Somebody {
  name: string;
  kind: "human" | "agent";
  avatar: SeatBadge["avatar"];
}

/** The people and the seat a browser's controls name. */
export interface People {
  /** The holder or a watcher, by the handle or login the engine gave. */
  person: (key: string) => Somebody;
  /** The seat whose browser it is, by the name the page gives it. */
  agent: (name: string) => Somebody;
  /** The reader. */
  reader: Somebody;
}

/** A person's key with no seat of the chart's behind it: a login as it is written, else a handle as one. */
function unseated(key: string): string {
  return loginKind(key) === null ? handleLabel(key) || "Somebody" : loginWords(key);
}

/** [People], off the chart and the reader this page holds. */
export function usePeople(): People {
  const seatOf = useSeatBadgeOf();
  const { handle, login } = useViewer();
  return useMemo(() => {
    const person = (key: string): Somebody => {
      const seat = seatOf(key);
      const name = seat.kind === undefined ? unseated(key) : seat.name;
      return { name, kind: "human", avatar: seat.avatar };
    };
    return {
      person,
      agent: (name) => ({ name: name || "Agent", kind: "agent", avatar: seatOf(name).avatar }),
      reader: person(handle || login),
    };
  }, [seatOf, handle, login]);
}

/** Who has the browser: their face, which says nothing the sentence does not, and the sentence. */
export function WhoHasIt({ who, sentence }: { who: Somebody; sentence: Sentence }) {
  return (
    <p className="browser-control-who">
      <SeatAvatar name={who.name} kind={who.kind} avatar={who.avatar} size="sm" decorative />
      {/* ONE FLEX ITEM, so the sentence wraps as one beside the face. */}
      <span>
        <Said sentence={sentence} />
      </span>
    </p>
  );
}
