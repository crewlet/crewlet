/**
 * What every screen says when the frame asked the engine who this browser is
 * and heard nothing back: the read ran out its deadline
 * (`SESSION_READ_TIMEOUT_MS`), never reached the engine, or was answered by
 * something in front of it, and the socket's viewer has not answered either.
 * Who answered is said where something did (`refusalText`): an auth proxy's
 * `401` is no session the engine refused, and the panel names it. An answer
 * that came back under the engine's mark and could not be read is said as
 * that, never as an engine that has not answered, and so is a read the
 * frame's own code failed on, saying nothing of what came back.
 *
 * DRAWN BY THE FRAME, IN PLACE OF THE SCREEN, as `AccessRefused` is. Without
 * a session the socket is not dialled, so every screen drew placeholders that
 * never resolved and nothing said why. This says what is known, that the
 * engine has not answered, and offers the one thing that can change it from
 * here: asking again.
 *
 * ONLY BEFORE ANY ANSWER. A tab that already knows who it is read by keeps
 * its screen when a later re-read fails; the state bar says the socket is
 * reconnecting, and that is the truth for it.
 */

import { useState } from "react";
import { Button, EmptyState } from "@crewlethq/ui";
import { ServerGlyph } from "@crewlethq/icons/glyphs";
import { useFrameSession } from "~/lib/frameSession.ts";
import { refusalText } from "~/lib/refusal.ts";

export function SessionUnanswered() {
  const session = useFrameSession();
  const [asking, setAsking] = useState(false);
  // WHO ANSWERED, where something did: nothing to say of a read nobody
  // answered, nor of one the frame's own code failed on, which knows nothing.
  const { error } = session;
  const answered =
    error !== null && error.status !== 0 && !error.fault ? `${refusalText(error)} ` : "";
  // WHAT CAME BACK UNDER THE ENGINE'S MARK AND COULD NOT BE READ reached it,
  // and a read the frame's own code failed on ([RestError.fault]) may have:
  // neither is said as an engine that has not answered or was not reached.
  const unread = error !== null && ((error.unread && error.marked) || error.fault);
  const askAgain = async () => {
    setAsking(true);
    await session.reload();
    setAsking(false);
  };
  return (
    <EmptyState
      icon={<ServerGlyph />}
      title={unread ? "Who is signed in here could not be read" : "The engine hasn’t answered"}
      description={
        unread
          ? `${answered}Try again.`
          : `${answered}Crewlet couldn’t reach the engine to check who is signed in here. Check that the engine is running and reachable from this browser, then try again.`
      }
      action={
        <Button variant="primary" loading={asking} onClick={() => void askAgain()}>
          Try again
        </Button>
      }
    />
  );
}
