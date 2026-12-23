/**
 * A model's name as a person reads it ("Claude Opus 5.5"), from the id its
 * entry runs, through the one place the dashboard reads model names: the
 * engine's `llm_models` answer for the entry's harness, which the wizard's
 * Model step reads too. It holds the harness's own aliases, each with the
 * model it runs today on the vendor's own service, and the public catalogue's
 * models. An id it names neither way is said as itself.
 *
 * READ ONCE PER HARNESS, for an admin: `llm_models` is an admin's question,
 * and the engine serves it from what it holds: its catalogue copy, fetched at
 * most once a day, and what the installed harness answered.
 * A member, and anybody while the answers arrive, reads each model by its id.
 */

import { useEffect, useMemo, useState } from "react";
import type { ModelSignInRoute } from "~/contract/models.ts";
import { useClient } from "~/lib/store-hooks.ts";
import type { ModelsAnswer } from "~/protocol/models.ts";

/** The harnesses that name their provider in the model id (`<provider>/<model>`), which `llm_models` asks for. */
const NAMED_PROVIDER: ReadonlySet<string> = new Set(["opencode", "pi"]);

/** The `llm_models` question that names a model on a harness, or null where none can. */
export function catalogueOf(
  harness: string,
  id: string,
): { harness: string; provider?: string } | null {
  if (!harness || harness === "custom" || !id) return null;
  if (!NAMED_PROVIDER.has(harness)) return { harness };
  const slash = id.indexOf("/");
  return slash > 0 ? { harness, provider: id.slice(0, slash) } : null;
}

/**
 * The name an answer gives an id: an alias by the model it runs, as the
 * catalogue names that or by its id, else the catalogue's own name; null where
 * it names none, or for an alias on a sign-in that may run it `elsewhere` (a
 * cloud account or a gateway), where the vendor's own answer is not its.
 */
export function nameIn(
  answer: Pick<ModelsAnswer, "aliases" | "models"> | null | undefined,
  id: string,
  elsewhere = false,
): string | null {
  if (!answer || !id) return null;
  const listed = (x: string) => answer.models.find((m) => m.id === x)?.name ?? null;
  const alias = answer.aliases.find((a) => a.id === id);
  if (!alias) return listed(id);
  return elsewhere ? null : (listed(alias.model) ?? alias.model);
}

/** Whether a saved model's calls leave the vendor's own service: a cloud provider's switch or a gateway in its `env`. */
const elsewhere = (route: ModelSignInRoute) => route === "env";

/** A saved model, as far as its name is read. */
interface NamedModel {
  harness: string;
  model: string;
  sign_in: { route: ModelSignInRoute };
}

/** A model's place in the names map: the harness, the id a name is read for and whether it runs elsewhere. */
export const nameKey = (m: NamedModel) =>
  `${m.harness} ${m.model}${elsewhere(m.sign_in.route) ? " elsewhere" : ""}`;

/**
 * The names of the models given, by [nameKey], read once per question for an
 * admin; empty for a member and until the answers arrive.
 */
export function useModelNames(
  models: readonly NamedModel[],
  enabled: boolean,
): ReadonlyMap<string, string> {
  const { socket } = useClient();
  const questions = useMemo(() => {
    const out = new Map<string, { harness: string; provider?: string }>();
    for (const m of models) {
      const q = catalogueOf(m.harness, m.model);
      if (q) out.set(JSON.stringify(q), q);
    }
    return out;
  }, [models]);
  const asked = [...questions.keys()].sort().join("|");
  const [answers, setAnswers] = useState<ReadonlyMap<string, ModelsAnswer>>(new Map());
  useEffect(() => {
    if (!enabled) return;
    let live = true;
    for (const [id, q] of questions) {
      socket.query("llm_models", q).then(
        (answer) => {
          if (live) setAnswers((had) => new Map(had).set(id, answer));
        },
        () => {
          // A question refused or unanswered leaves the model said by its id.
        },
      );
    }
    return () => {
      live = false;
    };
    // The questions' content is the dependency, not the map's identity.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [asked, enabled, socket]);
  return useMemo(() => {
    const out = new Map<string, string>();
    for (const m of models) {
      const q = catalogueOf(m.harness, m.model);
      const name = q
        ? nameIn(answers.get(JSON.stringify(q)), m.model, elsewhere(m.sign_in.route))
        : null;
      if (name) out.set(nameKey(m), name);
    }
    return out;
  }, [models, answers]);
}
