/**
 * A held call read whole, as the engine opens it for whoever may answer: its
 * question, then every argument, its standard input whole. A merge or a deploy
 * is drawn as its request, each value as text. Allow once names the digest of
 * this read, so it is never given from a view that showed less.
 */

import { CodeBlock, Stack, Text } from "@crewlethq/ui";
import type { McpHeldWhole } from "~/contract/mcp.ts";
import { clipUtf8 } from "~/lib/clip.ts";
import { releaseRequestOf } from "~/lib/delegation.ts";
import type { HeldCommandText } from "~/lib/heldCall.ts";
import { ReleaseRequestFacts } from "./Delegation.tsx";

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
      <CodeBlock plain wrap copyable code={held.command} />
      {held.stdin && (
        <>
          <Text as="p" variant="label">
            Standard input
          </Text>
          <CodeBlock plain wrap code={stdin} />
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

export function HeldCallWhole({ whole, act }: { whole: McpHeldWhole; act?: string | undefined }) {
  const request = releaseRequestOf(act, whole.arguments);
  return (
    <>
      <Text as="p" variant="body">
        {whole.question}
      </Text>
      {request ? (
        <ReleaseRequestFacts request={request} />
      ) : (
        <CodeBlock language="json" code={JSON.stringify(whole.arguments, null, 2)} />
      )}
    </>
  );
}
