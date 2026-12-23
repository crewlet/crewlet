/**
 * What the Advisor's model found when it looked into a finding by itself: what causes
 * it, what ends it, and what it read to say so.
 *
 * ITS WORDS ARE THE MODEL'S, and headed as the model's. WHEN IT LOOKED STANDS BESIDE
 * THEM: the finding goes on being checked and its numbers move, while these are of
 * that moment. What it read is said in the engine's words, for whoever doubts it.
 */

import { Text } from "@crewlethq/ui";
import { AgoTime } from "~/components/AgoTime.tsx";
import type { AdvisorFindingDetail, AdvisorLook } from "~/protocol/advisorFindings.ts";
import { marked } from "~/ui/Problems.tsx";

export function LookedInto({ finding: f }: { finding: AdvisorFindingDetail }) {
  if (!f.look && !f.looking) return null;
  return (
    <section className="col gap-1" aria-labelledby="advisor-look">
      <Text as="h3" variant="label" id="advisor-look">
        What the Advisor's model found
      </Text>
      {f.look ? <Found look={f.look} /> : null}
      {f.looking ? (
        <Text as="p" tone="secondary">
          {f.look
            ? "It is looking into this again now."
            : "It is looking into this now, for what causes it and what ends it."}
        </Text>
      ) : null}
    </section>
  );
}

function Found({ look }: { look: AdvisorLook }) {
  const came = cameTo(look);
  const said =
    look.outcome === "unclear" ? [came, look.cause, look.advice] : [look.cause, look.advice, came];
  return (
    <>
      {said.filter(Boolean).map((line) => (
        <Text as="p" key={line}>
          {marked(line)}
        </Text>
      ))}
      <Text as="p" variant="caption" tone="secondary">
        Looked into <AgoTime value={look.at} />.
        {look.read.length > 0 ? ` It read: ${look.read.join(" · ")}.` : ""}
      </Text>
    </>
  );
}

/**
 * What a look came to, where its own words do not say it. A setting or a deed with no
 * words is one whose words the engine would not keep: they named an address, or
 * repeated what somebody else wrote.
 */
function cameTo({ outcome, cause }: AdvisorLook): string {
  switch (outcome) {
    case "setting":
      return cause
        ? ""
        : "It found that a setting ends this, but not in words that may be shown here. Ask Crewlet can find which.";
    case "by_hand":
      return cause
        ? ""
        : "It found that somebody has to act, but not in words that may be shown here. Ask Crewlet can find what.";
    case "passed":
      return "It was over by then, with nothing left to do.";
    case "bug":
      return "It looks like a bug in Crewlet, which no setting ends.";
    case "unclear":
      return "It found no cause it could be sure of.";
  }
  return "";
}
