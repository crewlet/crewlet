/**
 * A seat's browser's screen while a panel of it is seen: one stream of the job
 * (`protocol/browserStream.ts`), its newest decoded frame as a picture the
 * panel draws, its newest view, and why the last stream stopped for good.
 *
 * A STREAM IS A WATCH THE ENGINE RECORDS, so one is open only while it serves
 * somebody looking: it opens while the panel is seen and allowed to open one
 * and no stop holds, stays open while the panel is seen whatever its views say
 * (a box its record keeps among them), and closes the moment it is not, with
 * no grace. Being allowed gates only a new stream, which the stream itself
 * redials; a stop holds until Watch or a new launch, except the person's own,
 * which holds across a launch until Watch or the panel goes, and a device
 * asking for less motion opens the panel under one.
 *
 * FRAMES ARE PICTURES TYPED HERE, `image/jpeg` whatever the stream says, each
 * an object URL, and ONE IS SHOWN ONLY ONCE IT IS DECODED: an `<img>` keeps its
 * picture only until the next one loads, and a browser may paint its box
 * before that one is decoded, empty. So each frame is first decoded off the
 * page by an image of its own, whose `decode()` the HTML standard settles once
 * the picture is ready to paint, and only then handed to the panel: its
 * `<img>` takes that decoded picture by its URL, from the document's list of
 * available images, and shows the one it replaces until then. Not
 * `decoding="sync"`: a hint a browser may ignore, decoding on the main thread
 * at paint.
 *
 * TWO PICTURES AT MOST, each an object URL of at most `BROWSER_MAX_FRAME_BYTES`
 * kept with the image that decoded it, so the decoded picture is held until it
 * goes: the one shown, which stays until a newer one has decoded, and the
 * newest frame decoding, since only the newest is worth showing. A newer frame
 * takes the decode's place, the one it overtakes revoked at once and its
 * decode's answer ignored; one that cannot be decoded is revoked, the picture
 * shown staying; the one shown goes once the next has decoded; every one goes
 * with the panel and with a new launch, in the commit that drops it, and from
 * that commit the stream acts no more, though React closes it a task later, so
 * neither a decode nor a record answering after touches anything. The last
 * picture stays while the panel does, the stream closed or not.
 */

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import {
  openBrowserStream,
  type BrowserStream,
  type BrowserStreamShown,
  type BrowserStreamState,
  type BrowserStreamStop,
} from "~/protocol/browserStream.ts";
import type { BrowserFrameMeta, BrowserView } from "~/protocol/types.ts";

/** A frame as the panel draws it: its picture's object URL and its metadata. */
export interface BrowserPicture {
  url: string;
  meta: BrowserFrameMeta;
}

export interface BrowserScreen {
  /** The newest frame decoded, the one the `<img>` is handed, or null before any. */
  frame: BrowserPicture | null;
  /** The newest view this mount's streams carried that [readableView] reads. */
  view: BrowserView | null;
  /** The newest view was refused; [view] keeps the last one read. */
  viewRefused: boolean;
  /** The newest view as it came, refused or not, for a reader that words either. */
  received: BrowserView | null;
  /** The open stream's state: `connecting` from the render that opens one, `closed` while none is. */
  state: BrowserStreamState;
  /** Why the last stream stopped for good, or null. */
  stop: BrowserStreamStop | null;
  /** A frame of the open stream's connection has arrived. */
  fresh: boolean;
  /** Watch, Watch here, Watch again: lift the stop, so a stream opens while one may. */
  again: () => void;
  /** Stop watching: close the stream at once, keeping the last picture. */
  halt: () => void;
}

/** A picture held, with the image that decoded it or is decoding it. */
interface Held {
  picture: BrowserPicture;
  decoder: HTMLImageElement;
}

/** The pictures held: the one shown, and the newest frame decoding. */
interface Pictures {
  shown: Held | null;
  decoding: Held | null;
}

/**
 * The screen of launchId, a job of turnId's run: a stream open while visible
 * and mayOpen (and no stop holds), and kept while visible; startHalted, read
 * once, opens the panel under its person's stop.
 */
export function useBrowserStream(
  turnId: string,
  launchId: string,
  opts: { visible: boolean; mayOpen: boolean; startHalted: boolean },
): BrowserScreen {
  const { visible, mayOpen } = opts;
  const key = `${turnId}|${launchId}`;
  const [frame, setFrame] = useState<BrowserPicture | null>(null);
  const [view, setView] = useState<BrowserView | null>(null);
  const [viewRefused, setViewRefused] = useState(false);
  const [received, setReceived] = useState<BrowserView | null>(null);
  const [state, setState] = useState<BrowserStreamState>("closed");
  const [stop, setStop] = useState<BrowserStreamStop | null>(() =>
    opts.startHalted ? { code: "halted", motion: true } : null,
  );
  const [fresh, setFresh] = useState(false);
  // THE OPEN STREAM, by the job it was opened for and its number: a stream
  // opened for another job is no open stream of this one.
  const [open, setOpen] = useState<{ key: string; n: number } | null>(null);
  const opened = useRef(0);
  const stream = useRef<BrowserStream | null>(null);
  const pictures = useRef<Pictures>({ shown: null, decoding: null });
  const isOpen = open !== null && open.key === key;
  // A STREAM ABOUT TO OPEN IS ALREADY CONNECTING: the effect below opens it in
  // the commit of the render that finds it may, so nothing reads it closed in
  // between (the panel's control keeps its node, and its focus, from Watch to
  // Stop watching, and the state's read is off before it asks again).
  const opening = !isOpen && visible && mayOpen && stop === null;

  const forget = useCallback(() => {
    for (const held of [pictures.current.shown, pictures.current.decoding]) {
      if (held) URL.revokeObjectURL(held.picture.url);
    }
    pictures.current = { shown: null, decoding: null };
  }, []);

  // ONLY THE NEWEST FRAME DECODES INTO THE PICTURE SHOWN: a decode answering
  // for one a newer frame overtook, or after a forget, finds another frame, or
  // none, in its place and touches nothing.
  const decode = useCallback((held: Held) => {
    const was = pictures.current.decoding;
    if (was) URL.revokeObjectURL(was.picture.url);
    pictures.current.decoding = held;
    held.decoder.decode().then(
      () => {
        const at = pictures.current;
        if (at.decoding !== held) return;
        if (at.shown) URL.revokeObjectURL(at.shown.picture.url);
        at.shown = held;
        at.decoding = null;
        setFrame(held.picture);
      },
      () => {
        const at = pictures.current;
        if (at.decoding !== held) return;
        URL.revokeObjectURL(held.picture.url);
        at.decoding = null;
      },
    );
  }, []);

  // A NEW JOB IS A NEW SCREEN: none of the last job's pictures, views or
  // stop, but its person's own. Dropped in the render that names the job, so
  // no render commits the last job's screen beside the new job's answer; its
  // pictures are revoked in the commit of that render, as they are in the
  // commit that unmounts the panel, before a decode can answer: one answering
  // in between would show the last job's picture, its URL then revoked.
  const [screened, setScreened] = useState(key);
  if (screened !== key) {
    setScreened(key);
    setFrame(null);
    setView(null);
    setViewRefused(false);
    setReceived(null);
    setFresh(false);
    setStop((was) => (was?.code === "halted" ? was : null));
  }
  // THE JOB ON SCREEN as the last commit left it, null once the panel goes: a
  // stream acts only for it. React closes a stream a task after the commit
  // that drops its job or the panel, and a record read in between would make
  // a picture nobody revokes, or show the last job's frame, view or stop as
  // the new job's.
  const onScreen = useRef<string | null>(null);
  useLayoutEffect(() => {
    onScreen.current = key;
    return () => {
      onScreen.current = null;
      forget();
    };
  }, [key, forget]);

  useEffect(() => {
    if (!visible) {
      setOpen(null);
      return;
    }
    if (!isOpen && mayOpen && stop === null) setOpen({ key, n: ++opened.current });
  }, [visible, mayOpen, stop, isOpen, key]);

  useEffect(() => {
    if (open === null || open.key !== key) return;
    let live = true;
    const acts = () => live && onScreen.current === key;
    const n = open.n;
    const shown = (record: BrowserStreamShown) => {
      if (record.kind === "view") {
        setReceived(record.head.view);
        setViewRefused(!record.readable);
        if (record.readable) setView(record.head.view);
        return;
      }
      const url = URL.createObjectURL(new Blob(record.parts as BlobPart[], { type: "image/jpeg" }));
      const decoder = new Image();
      decoder.src = url;
      decode({ picture: { url, meta: record.head.frame }, decoder });
      setFresh(true);
    };
    const watched = openBrowserStream(turnId, launchId, {
      record: (record) => {
        if (acts()) shown(record);
      },
      state: (next) => {
        if (!acts()) return;
        setState(next);
        if (next !== "live") setFresh(false);
        if (next === "closed") setOpen((was) => (was?.n === n ? null : was));
      },
      stop: (why) => {
        if (acts()) setStop(why);
      },
    });
    stream.current = watched;
    return () => {
      live = false;
      watched.close();
      if (stream.current === watched) stream.current = null;
      setState("closed");
      setFresh(false);
    };
  }, [open, key, turnId, launchId, decode]);

  const again = useCallback(() => setStop(null), []);

  const halt = useCallback(() => {
    stream.current?.close();
    setStop({ code: "halted", motion: false });
    setOpen(null);
  }, []);

  return {
    frame,
    view,
    viewRefused,
    received,
    state: isOpen || opening ? (state === "closed" ? "connecting" : state) : "closed",
    stop,
    fresh,
    again,
    halt,
  };
}
