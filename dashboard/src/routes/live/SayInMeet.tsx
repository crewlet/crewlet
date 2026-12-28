/**
 * What a person says to everyone in a meet between agents (`steer_meet`), under its
 * conversation.
 *
 * NOBODY IN IT WAITS FOR THEM: a person is never in a meet, so they may close the tab
 * without a word, and the box says what a message does instead. Each agent reads it at
 * its next step, and one that was done with the outcome is asked again.
 *
 * A MEET THAT ENDS FIRST KEEPS THEIR WORDS. No agent would read them there, so they are
 * not sent; they stay in the box, to be copied to the work the meet was about.
 */

import { useState } from "react";
import { Composer, FormField } from "@crewlethq/ui";
import { NamedRef } from "~/components/NamedRef.tsx";
import { RefusalNote, WriteButton, pressable } from "~/components/WriteButton.tsx";
import { MEET_MESSAGE_MAX_RUNES } from "~/contract/meet.ts";
import { useDictation } from "~/lib/dictation/source.ts";
import { useAct } from "~/lib/useAct.ts";
import type { MeetRow } from "~/protocol/index.ts";

const LABEL = "Message everyone in the meet";
const READ_WHEN = "Each agent reads it at its next step.";

export function SayInMeet({ meet }: { meet: MeetRow }) {
  const write = useAct("steer_meet");
  const [words, setWords] = useState("");
  const dictation = useDictation();
  const message = words.trim();
  const over = meet.status !== "open";
  if (over && message === "") return null;
  // COUNTED AS THE ENGINE COUNTS IT, and never a `maxLength`: what is typed past the
  // bound stays, and the send waits for it to be shortened.
  const length = [...message].length;
  const blocked = over
    ? "This meet is over."
    : length === 0
      ? "Write the message first."
      : length > MEET_MESSAGE_MAX_RUNES
        ? `A message is at most ${MEET_MESSAGE_MAX_RUNES} characters.`
        : undefined;
  const send = async () => {
    if (!pressable(write, blocked)) return;
    const result = await write.run(
      { meet_id: meet.id, message },
      { done: "Sent your message to the meet", landed: () => READ_WHEN },
    );
    // ONLY WHAT WAS SENT LEAVES THE BOX: more may have been typed meanwhile.
    if (result?.kind === "applied" || result?.kind === "pending")
      setWords((now) => (now === words ? "" : now));
  };
  return (
    <div className="col gap-1">
      <FormField
        label={LABEL}
        helper={
          over ? undefined : `${READ_WHEN} Nobody waits for you, so you can leave at any time.`
        }
        limit={{ length, max: MEET_MESSAGE_MAX_RUNES }}
      >
        {(field) => (
          <Composer
            id={field.id}
            aria-describedby={field.describedBy}
            aria-invalid={field.invalid}
            label={LABEL}
            value={words}
            readOnly={over}
            onChange={setWords}
            onSubmit={() => void send()}
            canSubmit={pressable(write, blocked)}
            sendHint={false}
            dictation={dictation}
            trailing={
              <WriteButton
                write={write}
                size="small"
                variant="secondary"
                showRefusal={false}
                blocked={blocked}
                onPress={() => void send()}
              >
                Send
              </WriteButton>
            }
          />
        )}
      </FormField>
      {over ? (
        <p className="t-body secondary">
          The meet ended before you sent this, and no agent would read it here now.
          {meet.work && (
            <>
              {" "}
              Write it on <NamedRef named={meet.work} /> instead.
            </>
          )}
        </p>
      ) : (
        <RefusalNote write={write} />
      )}
    </div>
  );
}
