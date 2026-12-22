/**
 * A page artifact, embedded: the engine mints a frame for the version on show
 * (a view ticket bound to this browser's sign-in, the artifact origin's URL
 * under it, and the sandbox and allow attributes), and the design system's
 * `SandboxedFrame` embeds it exactly as minted.
 *
 * THE FRAME NEVER OPENS A WINDOW. A link the page asks to open reaches the
 * page's host, which names the destination first (`LinkInterstitial`) and
 * opens it with no opener and no referrer once the reader says so (D16).
 *
 * THE PAGE TALKS TO THIS HOST, never to the engine: once the frame has checked
 * the page's hello it transfers one port, and every call on it is answered by
 * the [PageHost] built for this frame, bound to this artifact and version.
 *
 * ONE FRAME, ONE DOCUMENT. A page's frame opens its entry; a design's frame
 * opens the one artboard it names (`document`), under a ticket minted for that
 * board alone, so every board on a canvas is a frame of its own.
 *
 * THE COMMENT LAYER (`comments`): a page's pins are drawn over its frame from what it reports,
 * and a design's board lends its host to the design's layer for a point's picture.
 */

import { useEffect, useMemo, useRef, useState } from "react";
import {
  Button,
  LinkInterstitial,
  SandboxedFrame,
  SandboxedFrameNotice,
  SandboxedFramePlaceholder,
  type SandboxedFrameState,
} from "@crewlethq/ui";
import type { ThemeId } from "@crewlethq/tokens";
import {
  newActOpID,
  RestError,
  type ArtifactDetail,
  type ArtifactFrame,
} from "~/protocol/index.ts";
import { useRest } from "~/lib/useRest.ts";
import { useClient, useConnection } from "~/lib/store-hooks.ts";
import { useDensity, usePalette, useTheme } from "~/lib/prefs.ts";
import { noPagesWords } from "~/lib/artifacts/words.ts";
import { useViewer } from "~/lib/viewer.ts";
import { useOwned } from "~/lib/useOwned.ts";
import { mintFrame, reportReady } from "~/lib/artifacts/api.ts";
import type { ArtifactRoom } from "~/lib/artifacts/room.ts";
import { useDataStore } from "~/lib/artifacts/useDataStore.ts";
import { useArtifactPeople } from "~/lib/artifacts/people.ts";
import { rowID, type ArtifactDataStore } from "~/lib/artifacts/datastore.ts";
import type { BridgeViewer } from "~/runtime/bridge.ts";
import { PageHost } from "./host.ts";
import { PagePins } from "./comments/PagePins.tsx";
import { useComments } from "./comments/state.tsx";
import { pageRoster, pageSelf, pageViewer } from "./pageIdentity.ts";
import type { PresenceReport } from "./presence.ts";
import { refusalText } from "~/lib/refusal.ts";

/** Why a frame could not be minted, in the reader's words, from the engine's code. */
function mintRefusal(err: RestError, admin: boolean): string {
  // NOTHING ANSWERED: the client's own words for a deadline or a dropped
  // connection describe the transport, not the page.
  if (err.status === 0)
    return "The engine could not be reached. Check your connection, then try again.";
  // WHO ANSWERED, where the engine did not ([RestError.unanswered]): never
  // "the engine could not open this page" of a gateway's answer.
  if (err.unanswered) return refusalText(err);
  switch (err.code) {
    case "artifact_origin_unset":
      return noPagesWords(admin);
    case "artifact_not_framed":
      return "This version has no page to show.";
    case "session_revoked":
      return "Your sign-in is ending. Sign in again to open this page.";
    case "artifact_trashed":
      return "This artifact is in the trash. Restore it to open its page.";
    default:
      return err.detail || "The engine could not open this page. Try again in a moment.";
  }
}

/**
 * Whether asking again can open the page: a request nothing answered, an
 * answer something in front of the engine wrote, a budget spent for now, or
 * an engine that failed on its side. A version with no page, a trashed
 * artifact, a deployment with no artifact origin, an engine without the page's
 * runtime and a refused share answer the same however often — where the ENGINE says so ([RestError.unanswered]):
 * a gateway's body naming one of those codes, or its 4xx, says nothing of the
 * page, and asking again may open it.
 */
function mintRetryable(err: RestError): boolean {
  if (err.unanswered) return true;
  if (SETTLED_REFUSALS.has(err.code)) return false;
  return err.status === 429 || err.status >= 500;
}

/** The refusals a second ask answers the same. */
const SETTLED_REFUSALS = new Set([
  "artifact_origin_unset",
  "artifact_not_framed",
  "artifact_runtime_missing",
  "artifact_trashed",
  "session_revoked",
]);

export function FrameView({
  detail,
  version,
  room,
  presence,
  bridgeStores,
  document,
  title,
  print,
  onReady,
  className,
  dataNote = true,
  comments,
}: {
  detail: ArtifactDetail;
  version: number;
  room: ArtifactRoom;
  presence: PresenceReport;
  bridgeStores: Set<ArtifactDataStore>;
  /** The page the frame opens: a design's artboard. Left out, the version's entry. */
  document?: string | undefined;
  /** The frame's accessible name, where it is not the artifact's title. */
  title?: string | undefined;
  /** Prints this page alone when it asks (`crewlet.print()`); absent, a print is refused. */
  print?: (() => Promise<boolean>) | undefined;
  /** The page said hello and holds its port: it is drawn. */
  onReady?: (() => void) | undefined;
  className?: string | undefined;
  /** Says under an old version that its data is today's; off where the caller says it once for two. */
  dataNote?: boolean;
  /** Its part in the comments: `page` draws the page's pins over it, `board` lends its host. */
  comments?: "page" | "board" | undefined;
}) {
  const [attempt, setAttempt] = useState(0);
  const frame = useRest<ArtifactFrame>(`${detail.id}:${version}:${document ?? ""}:${attempt}`, () =>
    mintFrame(detail.id, version, document),
  );
  // The print a page asks for, read through a ref so a new callback never
  // rebuilds the host and drops the page's port.
  const printRef = useRef(print);
  printRef.current = print;
  const canPrint = print !== undefined;
  // WHEN THE FRAME WAS HANDED OVER, by this browser's clock: the ready report
  // measures from here to the page's hello.
  const handed = useRef(0);
  useEffect(() => {
    if (frame.data) handed.current = performance.now();
  }, [frame.data]);

  // WHAT THE FRAME'S TICKET GRANTS is what the page may use, and nothing
  // else: the origin tells the page's runtime that grant as it loads, so the
  // host tells it the same at the handshake. A list worked out here, from the
  // version or the head this tab had read (not loaded yet, or a page of the
  // history that does not name this version), could disagree with the grant,
  // so a page that asked before the handshake and one that asked after were
  // told different things, and a sheet on it said for good that its page
  // declared no datastore.
  const minted = frame.data;
  const capabilities = useMemo(() => minted?.capabilities ?? [], [minted]);
  const needsData = capabilities.includes("db") || capabilities.includes("state");
  // A PAGE IS OFFERED NO RETRY: its host mints a key for every call, so the
  // same ops sent again are a new write, and a write kept for a Retry would
  // be kept for nobody.
  const store = useDataStore(detail.id, { via: "bridge", version }, needsData, {
    offersRetry: false,
  });
  // THE PAGE'S STORE HEARS THE ROOM the viewer joined: the page's own store
  // writes as its version, and reads the same pushes as the sheet's.
  useEffect(() => {
    if (!store) return undefined;
    bridgeStores.add(store);
    return () => void bridgeStores.delete(store);
  }, [store, bridgeStores]);

  const [link, setLink] = useState<{ url: URL; answer: (opened: boolean) => void } | null>(null);
  const { socket } = useClient();
  const connection = useConnection();
  const viewer = useViewer();
  const people = useArtifactPeople();
  const [clientID] = useState(() => `page-${rowID()}`);
  // THE HOST IS OWNED BY AN EFFECT: it hears the page's store from the moment
  // it is made, so a memo would hand back one a cleanup had stopped.
  const host = useOwned(
    () =>
      !minted || (!store && needsData)
        ? null
        : new PageHost({
            artifact: detail.id,
            version,
            capabilities,
            socket,
            store,
            clientID,
            newKey: () => newActOpID(),
            openLink: (url) => new Promise<boolean>((answer) => setLink({ url, answer })),
            ...(canPrint ? { print: () => printRef.current?.() ?? Promise.resolve(false) } : {}),
            setPresence: (activity, focus) => {
              const { version: _v, ...rest } = focus;
              presence.at(Object.keys(rest).length > 0 ? rest : null, activity === "editing");
            },
          }),
    (made) => made.stop(),
    // The presence report is read through its stable `at`.
    [minted, detail.id, version, capabilities, socket, store, needsData, clientID, canPrint],
  );

  // WHO IS VIEWING, and the people a page may name, to a page that declared
  // it may know: display facts only, from the chart this tab holds.
  const knows = capabilities.includes("identity");
  const self = useMemo(
    () => pageSelf(viewer, people),
    // Read through the fields that name the reader.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [people, viewer.handle, viewer.kind, viewer.name],
  );
  const bridgeViewer = useMemo<BridgeViewer | null>(
    () => (knows ? pageViewer(viewer, self, detail.role) : null),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [knows, viewer.loading, viewer.anonymous, self, detail.role],
  );
  useEffect(() => host?.setViewer(bridgeViewer), [host, bridgeViewer]);
  useEffect(() => host?.setPeople(knows ? people.pagePeople : []), [host, knows, people]);
  useEffect(
    () => host?.setConnection(connection.connected ? "live" : "reconnecting"),
    [host, connection.connected],
  );
  // The reader's own session is in the room's roster too, named as the reader.
  const ownSession = room.state.kind === "joined" ? room.state.session : null;
  const roster = useMemo(
    () => pageRoster(room.roster, ownSession, self, people),
    [room.roster, ownSession, self, people],
  );
  useEffect(() => host?.setRoster(roster), [host, roster]);

  // A BOARD LENDS ITS PAGE to the design's comment layer, by the document it shows.
  const lendPage = useComments()?.lendPage;
  useEffect(() => {
    if (comments !== "board" || !host || !lendPage) return undefined;
    return lendPage(document ?? "", host);
  }, [comments, host, lendPage, document]);

  const [mode] = useTheme();
  const [palette] = usePalette();
  const [density] = useDensity();
  const theme = useMemo(
    () => ({ mode, palette: palette as ThemeId, density }),
    [mode, palette, density],
  );
  const [state, setState] = useState<SandboxedFrameState>("loading");
  const reported = useRef("");

  // EVERY STATE IS DRAWN IN THE ONE BOX the page will fill, by the frame's own
  // parts: the placeholder while the ticket is minted is the one the frame
  // shows until the page says hello, and a refused ticket is said exactly as
  // a page that failed to start is.
  const box = className ? `artifact-frame-box ${className}` : "artifact-frame-box";
  const name = title ?? detail.title;
  if (frame.error) {
    return (
      <div className={box}>
        <SandboxedFrameNotice
          className="artifact-frame"
          title={name}
          heading="This page could not be opened"
          action={
            mintRetryable(frame.error) ? (
              <Button variant="outline" size="small" onClick={() => setAttempt((n) => n + 1)}>
                Try again
              </Button>
            ) : undefined
          }
        >
          {mintRefusal(frame.error, viewer.admin)}
        </SandboxedFrameNotice>
      </div>
    );
  }
  if (!minted || !host)
    return (
      <div className={box}>
        <SandboxedFramePlaceholder className="artifact-frame" title={name} />
      </div>
    );
  const report = (outcome: "ready" | "failed") => {
    if (reported.current === minted.frame_url) return;
    reported.current = minted.frame_url;
    reportReady(minted.frame_url, outcome, performance.now() - handed.current);
  };
  const sandboxed = (
    <SandboxedFrame
      className="artifact-frame"
      src={minted.frame_url}
      origin={minted.origin}
      mode={minted.mode}
      sandbox={minted.sandbox}
      allow={minted.allow}
      title={name}
      theme={theme}
      nonce={minted.nonce}
      onReady={(port) => {
        report("ready");
        host.attach(port);
        onReady?.();
      }}
      onMessage={(data, port) => void host.receive(data, port)}
      onOpenLink={(url) => setLink({ url, answer: () => {} })}
      onStateChange={(next) => {
        setState(next);
        if (next === "failed" || next === "refused" || next === "outdated") report("failed");
        if (next !== "ready") host.detach();
      }}
      onReload={() => setAttempt((n) => n + 1)}
    />
  );
  return (
    <div className={box}>
      {comments === "page" ? (
        // THE PINS STAND OVER THE FRAME ALONE, in its own box.
        <div className="artifact-frame-stage">
          {sandboxed}
          <PagePins host={host} page={minted.document} />
        </div>
      ) : (
        sandboxed
      )}
      {dataNote && needsData && state === "ready" && version !== detail.head_number && (
        <p className="artifact-note">Every version shows today's data.</p>
      )}
      <LinkInterstitial
        url={link?.url ?? null}
        source={detail.title}
        onOpened={() => {
          link?.answer(true);
        }}
        onClose={() => {
          link?.answer(false);
          setLink(null);
        }}
      />
    </div>
  );
}
