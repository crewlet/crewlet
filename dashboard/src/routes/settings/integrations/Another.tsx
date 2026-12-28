/**
 * A connection that has yet to be made: a second account at an app a module
 * connects to, under a name a person gives it, or one of a module's products.
 * It is asked for with what it is to until it is made, and read like any other
 * from then on.
 */

import { useRef, useState, type FormEvent } from "react";
import { Button, FormField, Input, Skeleton } from "@crewlethq/ui";
import { ObjectHeader } from "~/app/frame/ObjectHeader.tsx";
import { useNavigator } from "~/app/router.tsx";
import { QueryState } from "~/components/common.tsx";
import { Modal } from "~/components/Modal.tsx";
import type { SetupToolState } from "~/contract/setup.ts";
import { asSentence } from "~/lib/format.ts";
import { refusalText } from "~/lib/refusal.ts";
import { useRest } from "~/lib/useRest.ts";
import { pathSegment, rest, RestError } from "~/protocol/index.ts";
import type { ConfigProblem } from "~/protocol/types.ts";
import { SetupForm } from "../SetupForm.tsx";
import type { ConnectionTo } from "./address.ts";
import { appHeading } from "./catalogue.tsx";
import { moduleEntries } from "./entries.ts";
import type { Model } from "./model.ts";

/** The empty form of a connection called `name`. */
const formOf = async (name: string, to: ConnectionTo, signal?: AbortSignal) =>
  (await rest.get(
    `/setup/integrations/${pathSegment(name)}?${new URLSearchParams(to)}`,
    signal,
  )) as SetupToolState;

/** Why the engine won't have the name: its own words about it, else its refusal's. */
function refusedName(err: unknown): string {
  const problems = err instanceof RestError ? err.body.problems : undefined;
  const [first] = Array.isArray(problems) ? (problems as Partial<ConfigProblem>[]) : [];
  const said = first?.said || first?.message;
  return said ? asSentence(said) : refusalText(err);
}

const pageOf = (name: string): string[] => ["company", "integrations", name];

/** Asks for the new connection's name, and opens its form once the engine takes the name. */
export function AnotherDialog({
  to,
  title,
  onClose,
}: {
  to: ConnectionTo;
  title: string;
  onClose: () => void;
}) {
  const nav = useNavigator();
  const [name, setName] = useState("");
  const [error, setError] = useState("");
  const [asking, setAsking] = useState(false);
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const wanted = name.trim();
    if (!wanted) return;
    setAsking(true);
    try {
      await formOf(wanted, to);
      nav.to(pageOf(wanted), { ...to, edit: "settings" });
      onClose();
    } catch (err) {
      setError(refusedName(err));
      setAsking(false);
    }
  };
  return (
    <Modal
      open
      onClose={onClose}
      title={title}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button
            type="submit"
            form="int-another"
            variant="primary"
            loading={asking}
            disabled={name.trim() === ""}
          >
            Continue
          </Button>
        </>
      }
    >
      <form id="int-another" className="int-dialog" onSubmit={(e) => void submit(e)}>
        <FormField
          label="Name"
          helper="What this connection is called here. It can't be changed later."
          error={error}
        >
          {(field) => (
            <Input
              id={field.id}
              value={name}
              onChange={(e) => {
                setError("");
                setName(e.target.value);
              }}
              placeholder={`${"module" in to ? to.module : to.product}_2`}
              autoComplete="off"
              spellCheck={false}
            />
          )}
        </FormField>
      </form>
    </Modal>
  );
}

/** The form of a connection nobody has made yet, at the address it will have. */
export function NewConnection({
  name,
  to,
  model,
}: {
  name: string;
  to: ConnectionTo;
  model: Model;
}) {
  const nav = useNavigator();
  const [saved, setSaved] = useState(false);
  // THE FORM CLOSES AFTER ITS SAVE TOO, and then this address is the new page's.
  const made = useRef(false);
  const asked = useRest(
    // NOT ASKED AGAIN ONCE IT IS MADE: the name is taken then, by this very one.
    saved ? null : `${name}: ${JSON.stringify(to)}`,
    (signal) => formOf(name, to, signal),
  );
  if (saved) return <Skeleton variant="text" rows={6} label="Connecting" />;
  const state = asked.data;
  if (!state) {
    return (
      <QueryState error={asked.code} refusal={asked.refusal} loading={asked.loading}>
        {null}
      </QueryState>
    );
  }
  const [entry] = moduleEntries(
    new Map(),
    new Map([[state.key, state]]),
    model.modules.data?.modules,
  );
  return (
    <>
      <ObjectHeader {...appHeading(entry!, 36)} description={entry!.description} />
      <SetupForm
        sections={[{ name: entry!.name, tool: state }]}
        title={entry!.name}
        to={to}
        // A KEY MADE FOR THE FORM MAKES NO CONNECTION, so it is not done yet.
        onKeyMade={() => asked.reload({ quiet: true })}
        onClose={() => {
          if (made.current) return;
          if ("module" in to) nav.replace(pageOf(to.module));
          else nav.replace(pageOf(to.base), { tab: "products" });
        }}
        onDone={() => {
          made.current = true;
          setSaved(true);
          model.watch();
          // WHAT IS LEFT AT ITS APP is on Settings, as after any module's save.
          nav.replace(pageOf(name), { ...to, tab: "settings" });
        }}
      />
    </>
  );
}
