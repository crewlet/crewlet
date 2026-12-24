/**
 * What the Advisor's model found when it looked into a finding by itself: what causes
 * it, what ends it, what it did about it, and what it read to say so.
 *
 * ITS WORDS ARE THE MODEL'S, and headed as the model's. WHEN IT LOOKED STANDS BESIDE
 * THEM: the finding goes on being checked and its numbers move, while these are of
 * that moment. What it read and what it did are said in the engine's words, for whoever
 * doubts it, the second beside the way to what it may do with nobody asked.
 */

import { Link, Text } from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import { AgoTime } from "~/components/AgoTime.tsx";
import type { AdvisorAct, AdvisorFindingDetail, AdvisorLook } from "~/protocol/advisorFindings.ts";
import { marked } from "~/ui/Problems.tsx";
import { actResult } from "./words.ts";

export function LookedInto({ finding: f }: { finding: AdvisorFindingDetail }) {
  if (!f.look && !f.looking) return null;
  const did = f.history.flatMap(({ act }) => (act && act.run === f.look?.run ? [act] : []));
  return (
    <section className="col gap-1" aria-labelledby="advisor-look">
      <Text as="h3" variant="label" id="advisor-look">
        What the Advisor's model found
      </Text>
      {f.look ? <Found look={f.look} did={did} /> : null}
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

function Found({ look, did }: { look: AdvisorLook; did: readonly AdvisorAct[] }) {
  const came = cameTo(look);
  const how = did.map(didWords).join(" · ");
  const fixed = look.outcome === "fixed";
  const said =
    look.outcome === "unclear" ? [came, look.cause, look.advice] : [look.cause, look.advice, came];
  return (
    <>
      {said.filter(Boolean).map((line) => (
        <Text as="p" key={line}>
          {marked(line)}
        </Text>
      ))}
      {fixed || how ? (
        <Text as="p">
          {fixed ? "It ended this by itself" : "It did this by itself"}
          {how ? `: ${how}` : ""}.{" "}
          <Link href={href(["settings", "advisor"])} size="inherit">
            What it may do
          </Link>
        </Text>
      ) : null}
      <Text as="p" variant="caption" tone="secondary">
        Looked into <AgoTime value={look.at} />.
        {look.read.length > 0 ? ` It read: ${look.read.join(" · ")}.` : ""}
      </Text>
    </>
  );
}

/** A thing it did, inside a sentence, with what became of it where it was not done. */
function didWords(act: AdvisorAct): string {
  const did = act.did.charAt(0).toLowerCase() + act.did.slice(1);
  return act.result === "taken" ? did : `${did} (${actResult(act)})`;
}

/**
 * What a look came to, where neither its own words nor what it did say it. A setting or a
 * deed with no words is one whose words the engine would not keep: they named an address, or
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
