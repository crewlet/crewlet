/**
 * A held command for a server, drawn beside its question for whoever may
 * approve it. It is its own module so a screen that only shows a held call's
 * answer ([HeldCallWhole], which the home board reaches) does not carry it.
 */

import { Stack, Text } from "@crewlethq/ui";
import { clipUtf8 } from "~/lib/clip.ts";
import type { HeldCommandText } from "~/lib/heldCall.ts";
import { ExactText } from "./ExactText.tsx";

/**
 * How much of a command's standard input a question draws, in bytes: the start
 * says what it is, and a script of up to 128 KiB would push the answer off the
 * screen. The review Allow once opens shows every byte.
 */
const STDIN_SHOWN_BYTES = 2048;

/**
 * A held command for a server, drawn beside its question for whoever may
 * approve it: the command, then the start of what it is given.
 */
export function HeldCommand({ held }: { held: HeldCommandText }) {
  const stdin = clipUtf8(held.stdin, STDIN_SHOWN_BYTES);
  return (
    <Stack gap={2}>
      <Text as="p" variant="label">
        Command
      </Text>
      <ExactText text={held.command} />
      {held.stdin && (
        <>
          <Text as="p" variant="label">
            Standard input
          </Text>
          <ExactText text={stdin} />
          {stdin !== held.stdin && (
            <Text as="p" variant="caption">
              This is its start. The review shows all of it.
            </Text>
          )}
        </>
      )}
    </Stack>
  );
}
