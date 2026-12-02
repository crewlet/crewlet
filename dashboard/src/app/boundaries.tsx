/**
 * Where a render error stops.
 *
 * WITHOUT A BOUNDARY, A RENDER ERROR UNMOUNTS THE WHOLE APPLICATION — React's
 * contract, and what a seat whose `llm` was a per-phase mapping once did to
 * this dashboard: a blank page, no navigation, and no way to learn which
 * screen or which field. So every region that draws what the engine sent has
 * one, and each takes down only itself:
 *
 * - the ROUTED SCREEN ([ScreenBoundary], `App.tsx`), reset by the whole
 *   address, so going anywhere else, or asking the same screen another
 *   question, is a fresh chance to render;
 * - the PEEK (`frame/PeekHost.tsx`), reset by the object it shows, inside the
 *   rail so the rail's own close and `Open ↗` still work;
 * - each LAYER the frame raises (`Shell.tsx` — the command palette and the New
 *   task sheet, [LayerBoundary]), whose fallback is a dialog of its own that
 *   closes the way the layer does;
 * - each LIVE SECTION OF THE SIDEBAR ([RailBoundary], `sidebar/Sidebar.tsx`),
 *   so a malformed project row costs the Projects list and never the
 *   navigation above it;
 * - ASK CREWLET'S PANEL ([AsideBoundary]), and inside its chunk the thread of
 *   a conversation (`assistant/chunk/Conversation.tsx`) and each of its turns
 *   (`assistant/chunk/Thread.tsx`), so one answer that cannot be drawn costs
 *   that answer, and the conversation, its composer and New conversation stay.
 *
 * WHAT A READER CAN DO IS IN EVERY FALLBACK: try again, a way out, and the
 * error's details to copy for a report ([DrawFailed]), never a raw message
 * and a Close alone.
 *
 * NOT THE SHELL. The frame around a screen is how a reader gets somewhere
 * else, and a boundary wrapping it would take the way out down with the
 * failure it reports.
 *
 * A screen's code arrives in a chunk (`lazyScreen.ts`), so [ScreenBoundary]
 * is also where a chunk that never came is drawn — as its own sentence, with a
 * Reload, because what fixes it is a reload and not a report.
 */

import { Suspense, useLayoutEffect, useRef, type ReactNode, type RefObject } from "react";
import {
  AppShell,
  Button,
  Callout,
  CopyButton,
  ErrorBoundary,
  SidePanel,
  Skeleton,
  SidebarNav,
  StatusDot,
} from "@crewlethq/ui";
import { ProductMark } from "@crewlethq/icons/product-mark";
import { Modal } from "~/components/Modal.tsx";
import { ChunkLoadError, ChunkRegion } from "./lazyScreen.ts";

/** Reload the page — the one fix for a chunk from another engine version. */
function reload(): void {
  location.reload();
}

/** What a report of a render error needs: its message and where it was thrown. */
export function errorDetails(error: Error): string {
  const head = `${error.name}: ${error.message}`;
  const stack = error.stack ?? "";
  // V8 starts its stack with the head; WebKit's and Gecko's do not.
  return stack.startsWith(head) ? stack : [head, stack].filter(Boolean).join("\n");
}

/**
 * A part of the page that could not be drawn: what it was, what still works,
 * the caller's ways out, and Copy details for a report. The thrown message is
 * a developer's sentence, so it is copied, never shown as the explanation.
 * A composition of the kit's Callout and buttons for this app, not a primitive.
 */
export function DrawFailed({
  title,
  error,
  alert,
  actions,
  children,
}: {
  title: string;
  error: Error;
  /**
   * Said at once as an alert. A region that fails as a whole alerts; one of
   * many (a turn) does not, so a reload with several failed turns is no burst.
   */
  alert: boolean;
  /** Try again first, then any way out the place offers. */
  actions: ReactNode;
  /** What still works, and what to do if it keeps happening. */
  children: ReactNode;
}) {
  return (
    <Callout
      variant="warning"
      role={alert ? "alert" : undefined}
      title={title}
      action={
        <span className="boundary-actions">
          {actions}
          <CopyButton
            size="small"
            variant="ghost"
            text={() => errorDetails(error)}
            label="Copy details"
          />
        </span>
      }
    >
      {children}
    </Callout>
  );
}

/**
 * A boundary around a box of its own that takes focus back once Try again has
 * drawn it again: the button that held focus is gone with the fallback, and
 * focus would fall to the body. The box takes focus but is no Tab stop;
 * `className` lays it out where it stands.
 */
export function RecoveringBoundary({
  resetKey,
  className,
  fallback,
  children,
}: {
  resetKey?: string | undefined;
  className: string;
  /** The failure, and `retry`, which draws the region again and focuses it. */
  fallback: (error: Error, retry: () => void) => ReactNode;
  children: ReactNode;
}) {
  const region = useRef<HTMLDivElement>(null);
  const retried = useRef(false);
  return (
    <div ref={region} tabIndex={-1} className={className}>
      <ErrorBoundary
        resetKey={resetKey}
        // A RETRY THAT THREW AGAIN focuses nothing later.
        onError={() => {
          retried.current = false;
        }}
        fallback={(error, reset) =>
          fallback(error, () => {
            retried.current = true;
            reset();
          })
        }
      >
        <FocusOnceRetried retried={retried} region={region} />
        {children}
      </ErrorBoundary>
    </div>
  );
}

/** Focuses `region` as the content a retry drew again mounts. */
function FocusOnceRetried({
  retried,
  region,
}: {
  retried: RefObject<boolean>;
  region: RefObject<HTMLDivElement | null>;
}) {
  useLayoutEffect(() => {
    if (!retried.current) return;
    retried.current = false;
    region.current?.focus({ preventScroll: true });
  }, [retried, region]);
  return null;
}

/**
 * A chunk that did not arrive: what happened, and the two ways out.
 *
 * RELOAD FIRST, because the usual cause is an upgrade and nothing else fixes
 * that. TRY AGAIN beside it, because the other cause is a dropped request,
 * and `lazyScreen.ts` forgets a failed load once no region can show it — this
 * fallback taking the region's place is what ends the region's attempt — so a
 * retry really does ask again.
 */
function ChunkFailed({ error, reset }: { error: ChunkLoadError; reset: () => void }) {
  return (
    <Callout
      variant="neutral"
      role="alert"
      title={error.title}
      action={
        <span className="boundary-actions">
          <Button variant="primary" size="small" onClick={reload}>
            Reload
          </Button>
          <Button variant="ghost" size="small" onClick={reset}>
            Try again
          </Button>
        </span>
      }
    >
      {error.advice}
    </Callout>
  );
}

/**
 * The inner half of a screen's or a peek's pair: it draws a chunk that never
 * came and RETHROWS everything else.
 *
 * A boundary whose own fallback throws hands the error to the boundary above
 * it — React's contract — so the outer one, the kit's plain block with the
 * message a report needs, draws every other failure exactly as the kit draws
 * it, and nothing here keeps a second copy of that block.
 */
function chunkOnly(error: Error, reset: () => void): ReactNode {
  if (!(error instanceof ChunkLoadError)) throw error;
  return <ChunkFailed error={error} reset={reset} />;
}

/**
 * The pair every routed region gets: the kit's block outside, the chunk's
 * sentence inside, and the suspense boundary innermost.
 *
 * THE ERROR BOUNDARIES ARE OUTSIDE THE SUSPENSE, so a chunk that rejects —
 * which `Suspense` does not catch — lands in them. THE CHUNK'S REGION IS
 * INSIDE THE ONE THAT DRAWS THE CHUNK'S SENTENCE, so drawing it ends the
 * region's attempt and the cache forgets the failure (`lazyScreen.ts`'s
 * [ChunkRegion]); outside it, the failure would be kept while the sentence was
 * on screen, and Try again would be handed it rather than ask again.
 */
function Guarded({
  what,
  loading,
  rows,
  resetKey,
  region = resetKey,
  children,
}: {
  what: string;
  loading: string;
  rows: number;
  resetKey: string;
  /** What one attempt at a chunk spans, where that is not `resetKey`. */
  region?: string;
  children: ReactNode;
}) {
  return (
    <ErrorBoundary resetKey={resetKey} title={`${what} could not be drawn`}>
      <ErrorBoundary resetKey={resetKey} fallback={chunkOnly}>
        <ChunkRegion resetKey={region}>
          <Suspense fallback={<Skeleton variant="text" rows={rows} label={loading} />}>
            {children}
          </Suspense>
        </ChunkRegion>
      </ErrorBoundary>
    </ErrorBoundary>
  );
}

/**
 * The routed screen. `resetKey` is the whole address: a filter is another
 * question and may not throw, so a failure is not kept past it, and React
 * retries a throwing tree before it commits, so the same throw redraws the same
 * card with no flash. `region` is the path: a new filter is the same screen's
 * code, so it is not a new attempt at the chunk.
 */
export function ScreenBoundary({
  resetKey,
  region,
  children,
}: {
  resetKey: string;
  region?: string;
  children: ReactNode;
}) {
  return (
    <Guarded
      what="This screen"
      loading="Loading this screen"
      rows={6}
      resetKey={resetKey}
      region={region}
    >
      {children}
    </Guarded>
  );
}

/**
 * The peek's body, reset by the object it shows, so `[` and `]` step off a
 * peek that threw onto one that may not.
 */
export function PeekBoundary({ resetKey, children }: { resetKey: string; children: ReactNode }) {
  return (
    <Guarded what="This preview" loading="Loading this preview" rows={4} resetKey={resetKey}>
      {children}
    </Guarded>
  );
}

/**
 * The assistant's panel, a chunk the frame loads the first time it opens.
 *
 * ITS FALLBACKS KEEP A WAY OUT: the panel's own head (and its Close) is the
 * chunk's, and the Ask button is not drawn while the panel is open. So the
 * chunk loading draws the panel's head over a skeleton, a panel that never
 * loaded is a sentence with Reload and Close, and one that threw offers Try
 * again and Close. A turn or a thread that throws is caught inside the chunk,
 * which keeps New conversation; this one catches the panel's own parts.
 *
 * Its region sits inside the boundary, as a layer's does ([LayerBoundary]):
 * the panel is mounted only while open, so drawing the failure and closing
 * it ends the attempt, and the panel opened again asks for its chunk again.
 */
export function AsideBoundary({ onClose, children }: { onClose: () => void; children: ReactNode }) {
  return (
    <RecoveringBoundary
      className="assistant-region"
      fallback={(error, retry) =>
        error instanceof ChunkLoadError ? (
          <Callout
            variant="neutral"
            role="alert"
            title={error.title}
            action={
              <span className="boundary-actions">
                <Button variant="primary" size="small" onClick={reload}>
                  Reload
                </Button>
                <Button variant="ghost" size="small" onClick={onClose}>
                  Close
                </Button>
              </span>
            }
          >
            {error.advice}
          </Callout>
        ) : (
          <DrawFailed
            title="Ask Crewlet could not be drawn"
            error={error}
            alert
            actions={
              <>
                <Button variant="secondary" size="small" onClick={retry}>
                  Try again
                </Button>
                <Button variant="ghost" size="small" onClick={onClose}>
                  Close
                </Button>
              </>
            }
          >
            Try again, or close Ask Crewlet and open it again. Your conversations are kept. If this
            keeps happening, copy the details for a report.
          </DrawFailed>
        )
      }
    >
      <ChunkRegion>
        <Suspense
          fallback={
            <SidePanel
              title="Ask Crewlet"
              icon={<ProductMark product="assistant" size="md" />}
              onClose={onClose}
              labels={{ close: () => "Close Ask Crewlet" }}
            >
              <Skeleton variant="text" rows={3} label="Loading Ask Crewlet" />
            </SidePanel>
          }
        >
          {children}
        </Suspense>
      </ChunkRegion>
    </RecoveringBoundary>
  );
}

/**
 * A layer the frame raises over the screen: the command palette, the New task
 * sheet. Its fallback is a DIALOG, not a block: the layer is over the screen,
 * and a block drawn where it was mounted would land below the frame, out of
 * sight, with the layer's own focus trap gone. The dialog closes the way the
 * layer does, and the next press opens a fresh one.
 *
 * A LAYER'S CODE CAN ARRIVE IN A CHUNK (the sheet is the Worklet workspace's, the
 * palette a chunk of its own), so
 * a load in flight draws nothing — the layer is not on screen until it is —
 * and a chunk that never came is this dialog, carrying the chunk's own
 * sentence about reloading. Its region sits inside the boundary for the same
 * reason a screen's does (see [Guarded]): the dialog taking the layer's place
 * ends the attempt, so the layer opened again asks again.
 */
export function LayerBoundary({
  title,
  onClose,
  children,
}: {
  /** What could not be drawn: "Search", "New task". */
  title: string;
  onClose: () => void;
  children: ReactNode;
}) {
  return (
    <ErrorBoundary
      fallback={(error) => (
        <Modal
          open
          onClose={onClose}
          size="sm"
          title={`${title} could not be drawn`}
          footer={
            error instanceof ChunkLoadError ? (
              <>
                <Button variant="secondary" onClick={onClose}>
                  Close
                </Button>
                <Button variant="primary" onClick={reload}>
                  Reload
                </Button>
              </>
            ) : (
              <Button variant="secondary" onClick={onClose}>
                Close
              </Button>
            )
          }
        >
          <p className="boundary-message">
            {error instanceof ChunkLoadError ? error.advice : error.message || error.name}
          </p>
        </Modal>
      )}
    >
      <ChunkRegion>
        <Suspense fallback={null}>{children}</Suspense>
      </ChunkRegion>
    </ErrorBoundary>
  );
}

/**
 * One live section of the sidebar. Its fallback keeps the section's heading,
 * so the reader can see WHICH list is missing, and a compact Try again sized
 * for the rail rather than the kit's panel-sized block.
 *
 * `resetKey` is the path, as for the screen: the sidebar is re-rendered on
 * every navigation, and a section that threw on one screen's data gets a
 * fresh chance on the next.
 *
 * `compact` is for the rail head's status, which has a dot's room rather than
 * a section's: the fallback is the kit's head status in danger, named for
 * what failed, and pressing it tries again.
 */
export function RailBoundary({
  label,
  resetKey,
  compact = false,
  children,
}: {
  label: string;
  resetKey: string;
  compact?: boolean;
  children: ReactNode;
}) {
  return (
    <ErrorBoundary
      resetKey={resetKey}
      fallback={(_error, reset) =>
        compact ? (
          <AppShell.RailStatus
            icon={<StatusDot tone="danger" />}
            label={`${label} could not be drawn. Try again`}
            onClick={reset}
          >
            {`${label} could not be drawn`}
          </AppShell.RailStatus>
        ) : (
          <SidebarNav.Group label={label}>
            <p className="side-failed" role="alert">
              Could not be drawn.{" "}
              <Button variant="ghost" size="small" onClick={reset}>
                Try again
              </Button>
            </p>
          </SidebarNav.Group>
        )
      }
    >
      {children}
    </ErrorBoundary>
  );
}
