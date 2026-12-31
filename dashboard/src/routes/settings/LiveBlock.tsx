/**
 * A block the engine redraws from what the form holds (`public.live`), and the
 * key such a block needs, made when the form opens (`mint_first`).
 *
 * The block holds public names and a public half alone, so it follows what is
 * typed without a save: the engine draws it (`POST .../draw`) from the typed
 * values of the fields it is drawn from, each held to its own rule first.
 */

import { useEffect, useRef, useState, type ReactNode } from "react";
import { Callout, CodeBlock } from "@crewlethq/ui";
import { pathSegment, rest, RestError } from "~/protocol/index.ts";
import type { SetupPublicView, SetupRequirement } from "~/contract/setup.ts";
import { refusalText } from "~/lib/refusal.ts";
import type { ConnectionTo } from "./integrations/address.ts";
import { untilReady } from "./untilReady.ts";

/** How long typing rests before the block is redrawn. */
const REDRAW_MS = 250;

/** The fields of one form section that `mint_first` asks to make, not yet held. */
export function mintsFirst(reqs: SetupRequirement[]): string[] {
  return reqs.filter((r) => r.kind === "secret" && r.mint_first && !r.present).map((r) => r.field);
}

/**
 * Makes each `mint_first` value the form's sections lack, once per form, then
 * refreshes the form so its block is drawn. Answers what went wrong, if anything.
 * `to` is the form's own: what a connection not made yet is to.
 */
export function useMintFirst(
  sections: { kind: string; seat?: string; requirements: SetupRequirement[] }[],
  refresh: () => Promise<void>,
  to?: ConnectionTo,
): string | undefined {
  const asked = useRef(new Set<string>());
  const [failed, setFailed] = useState<string>();
  useEffect(() => {
    for (const { kind, seat, requirements } of sections) {
      const fields = mintsFirst(requirements);
      const key = `${kind}/${seat ?? ""}`;
      if (fields.length === 0 || asked.current.has(key)) continue;
      asked.current.add(key);
      rest
        .request("POST", `/setup/integrations/${pathSegment(kind)}/inputs`, {
          ...(to ? { query: to } : {}),
          body: {
            generate: fields,
            summary: "Made the key for the setup block",
            ...(seat ? { seat } : {}),
          },
        })
        .then(refresh)
        // WHO ANSWERED, where the engine did not ([RestError.unanswered]).
        .catch((err: unknown) =>
          setFailed(
            err instanceof RestError && !err.unanswered
              ? err.detail || err.sentence
              : refusalText(err),
          ),
        );
    }
  }, [sections, refresh, to]);
  return failed;
}

/** What a redraw answered: the block, or why there is none (said at a field when one is named). */
type Drawn = { view: SetupPublicView } | { note: string; atField: boolean };

/**
 * A live block, drawn first as the engine listed it (nothing for an installed
 * module's, which its program writes once asked) and then from what is
 * typed in `typed` (the fields it is drawn from), the latest answer winning. One
 * whose program is not ready yet is asked again until it is ([untilReady]).
 */
export function LiveBlock({
  kind,
  field,
  called,
  view,
  again,
  typed,
  to,
  onRefused,
}: {
  kind: string;
  field: string;
  /** What the form calls it, as a sentence names it: "setup script", "public key". */
  called: string;
  view: SetupPublicView;
  /** That the block has to be used again, said above it and only where there is one. */
  again?: ReactNode;
  /** The form's values for the fields the block is drawn from. */
  typed: Record<string, string>;
  /** What a connection not made yet is to, as the form has it. */
  to?: ConnectionTo;
  /** A typed value the engine refused, said at its own field. */
  onRefused?: (field: string, said: string) => void;
}) {
  const refused = useRef(onRefused);
  useEffect(() => {
    refused.current = onRefused;
  });
  // A MODULE'S TEXT IS LISTED EMPTY: its program writes it only once the form asks.
  const [drawn, setDrawn] = useState<Drawn | undefined>(view.text ? { view } : undefined);
  const asked = JSON.stringify({ values: typed, query: to });
  useEffect(() => {
    let wanted = true;
    const timer = setTimeout(() => {
      const { values, ...whose } = JSON.parse(asked) as {
        values: Record<string, string>;
        query?: ConnectionTo;
      };
      untilReady(
        () =>
          rest.request("POST", `/setup/integrations/${pathSegment(kind)}/draw`, {
            ...whose,
            body: { field, values },
          }),
        () => wanted,
      )
        .then(({ body: answer }) => {
          if (!wanted) return;
          const { public: next, needs } = answer as { public?: SetupPublicView; needs?: string };
          setDrawn(
            next
              ? { view: next }
              : {
                  note: needs ?? "Fill in the form, and Crewlet writes it here.",
                  atField: false,
                },
          );
        })
        .catch((err: unknown) => {
          if (!wanted) return;
          // AN ANSWER THE ENGINE DID NOT WRITE ([RestError.unanswered]) names no
          // field and says nothing of what is typed: it is said as who answered.
          const turned = err instanceof RestError && !err.unanswered ? err : null;
          const note = turned
            ? turned.detail || turned.hint || "Crewlet can't write this from what is typed."
            : refusalText(err);
          const at = turned ? String(turned.body.field ?? "") : "";
          if (at) refused.current?.(at, note);
          setDrawn({ note, atField: at !== "" });
        });
    }, REDRAW_MS);
    return () => {
      wanted = false;
      clearTimeout(timer);
    };
  }, [kind, field, asked]);
  if (!drawn) return <Callout variant="neutral" title={`Writing the ${called}…`} live="polite" />;
  if ("note" in drawn) {
    return drawn.atField ? (
      <Callout
        variant="neutral"
        title={`Fix the answer above to see the ${called}`}
        live="polite"
      />
    ) : (
      <Callout variant="neutral" title="Not written yet" live="polite">
        {drawn.note}
      </Callout>
    );
  }
  return (
    <>
      {again}
      <CodeBlock code={drawn.view.text} language={drawn.view.language} wrap={false} />
    </>
  );
}
