/**
 * What a ranked search did not cover, said above its hits because it is a fact
 * about every one of them: the sentence (`searchCoverageNote`, null for a
 * complete search) and each node that did not answer, with why.
 */

import { Callout, InlineCode, NoticeList } from "@crewlethq/ui";
import { searchCoverageNote } from "~/lib/search.ts";
import type { SearchCoverage } from "~/protocol/index.ts";

export function SearchCoverageNote({
  answer,
}: {
  answer: { available: boolean; coverage: SearchCoverage } | null;
}) {
  // A SEARCH THAT DID NOT RUN COVERS NO NODE EITHER, and its screen says why.
  const note = answer?.available ? searchCoverageNote(answer) : null;
  if (!note) return null;
  return (
    <Callout variant="warning">
      {note.sentence}
      <NoticeList
        notices={note.nodes.map((n) => ({
          key: n.id,
          subject: <InlineCode>{n.id}</InlineCode>,
          title: n.error || "did not answer",
        }))}
      />
    </Callout>
  );
}
