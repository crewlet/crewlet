/**
 * The panel one setting of a node is typed in, or of the whole fleet: what it
 * does, in the engine's own words, under the control its type takes.
 *
 * IT ADDS A CHANGE AND MAKES NONE: each one made in a node's file restarts the
 * node, so several are put together first (`NodeSettings`), and one of the
 * whole fleet is looked at first (`FleetSettings`). What an empty field adds
 * is the setting taken out.
 */

import {
  DurationField,
  Input,
  KeyValueRows,
  NumberField,
  SegmentedControl,
  Select,
  SettingForm,
  TagsInput,
  durationValue,
  type DurationValue,
  type KeyValueRow,
} from "@crewlethq/ui";
import { useId, useState, type ReactNode } from "react";
import type { NodeSetting, NodeSettingInForce } from "~/contract/nodeSettings.ts";
import { REDACTED } from "~/lib/format.ts";
import {
  holds,
  readCredential,
  readLength,
  readList,
  readNumber,
  readPairs,
  readSize,
  readText,
  sizeText,
  type NodeSettingKind,
  type TypedSetting,
} from "~/lib/nodeSettingChange.ts";
import {
  defaultWords,
  goSeconds,
  settingCounts,
  settingLabel,
  settingWords,
} from "~/lib/nodeSettings.ts";
import { marked } from "~/ui/Problems.tsx";

interface EditorProps {
  setting: NodeSetting;
  /** What it opens on: the change not made yet, else what the file holds, undefined for nothing. */
  held: unknown;
  /** What the node runs with, by which a setting that nobody gives says its default. */
  inForce: NodeSettingInForce | undefined;
  /** What the panel's button says: that the change joins others, where nothing is said here. */
  saveLabel?: string;
  onAdd: (value: unknown) => void;
  onClose: () => void;
}

/** How one kind of setting is typed. */
interface Field<S> {
  open: S;
  read: (state: S) => TypedSetting;
  draw: (props: {
    id: string;
    describedBy: string | undefined;
    state: S;
    set: (next: S) => void;
    error: boolean;
  }) => ReactNode;
}

export function NodeSettingEditor({ kind, ...props }: EditorProps & { kind: NodeSettingKind }) {
  const { setting, held, inForce } = props;
  const label = settingLabel(setting.path);
  const unset = inForce?.from === "default" ? inForce.value : undefined;
  const byDefault = defaultWords(setting.path, inForce);
  const text = held === undefined || held === null ? "" : String(held);
  const line = (read: (typed: string) => TypedSetting, open: string, placeholder: string) => (
    <Editor<string>
      {...props}
      field={{
        open,
        read,
        draw: ({ id, describedBy, state, set, error }) => (
          <Input
            id={id}
            aria-describedby={describedBy}
            aria-invalid={error || undefined}
            autoFocus
            spellCheck={false}
            autoComplete="off"
            value={state}
            placeholder={placeholder}
            onChange={(e) => set(e.target.value)}
          />
        ),
      }}
    />
  );
  switch (kind) {
    case "switch":
      return (
        <Editor<string>
          {...props}
          field={{
            open: text,
            read: (state) => ({ ok: true, value: state === "" ? null : state === "true" }),
            draw: ({ state, set }) => (
              <SegmentedControl
                label={label}
                semantics="radio"
                value={state}
                options={[
                  { value: "", label: byDefault },
                  { value: "true", label: settingWords(setting.path, true) },
                  { value: "false", label: settingWords(setting.path, false) },
                ]}
                onValueChange={set}
              />
            ),
          }}
        />
      );
    case "choice":
      return (
        <Editor<string>
          {...props}
          field={{
            open: text,
            read: (state) => ({ ok: true, value: state || null }),
            draw: ({ id, describedBy, state, set, error }) => (
              <Select
                id={id}
                ariaLabel={label}
                aria-describedby={describedBy}
                error={error}
                value={state}
                options={[
                  { value: "", label: byDefault },
                  ...(setting.enum ?? []).map((value) => ({ value, label: value })),
                ]}
                onChange={(next) => set(String(next))}
              />
            ),
          }}
        />
      );
    case "number":
      return (
        <Editor<string>
          {...props}
          field={{
            open: text,
            read: (state) => readNumber(setting, state),
            draw: ({ id, describedBy, state, set, error }) => (
              <NumberField
                id={id}
                aria-describedby={describedBy}
                focusOnMount
                value={state}
                onValueChange={set}
                defaultValue={typeof unset === "number" ? unset : undefined}
                min={setting.minimum ?? undefined}
                max={setting.maximum ?? undefined}
                unit={settingCounts(setting.path) || undefined}
                error={error}
              />
            ),
          }}
        />
      );
    case "duration":
      return (
        <Editor<DurationValue>
          {...props}
          field={{
            open: durationValue(goSeconds(text), goSeconds(String(unset ?? "")), LENGTHS),
            read: readLength,
            draw: ({ id, describedBy, state, set, error }) => (
              <DurationField
                id={id}
                aria-describedby={describedBy}
                focusOnMount
                value={state}
                onValueChange={set}
                units={LENGTHS}
                error={error}
              />
            ),
          }}
        />
      );
    case "choices":
    case "list":
      return (
        <Editor<string[]>
          {...props}
          field={{
            open: Array.isArray(held) ? held.map(String) : [],
            read: readList,
            draw: ({ id, describedBy, state, set, error }) => (
              <TagsInput
                id={id}
                label={label}
                aria-describedby={describedBy}
                aria-invalid={error || undefined}
                focusOnMount
                monospace
                allowCustom={kind === "list"}
                options={setting.enum?.map((value) => ({ value }))}
                value={state}
                onChange={set}
              />
            ),
          }}
        />
      );
    case "pairs":
      return (
        <Editor<KeyValueRow[]>
          {...props}
          field={{
            open: Object.entries((held ?? {}) as Record<string, unknown>).map(
              ([key, value], i) => ({
                id: String(i),
                key,
                value: String(value),
              }),
            ),
            read: readPairs,
            draw: ({ state, set }) => (
              <KeyValueRows
                label={label}
                hideLabel
                keyLabel="Name"
                valueLabel="Value"
                labels={{ add: "Add one" }}
                value={state}
                onChange={set}
              />
            ),
          }}
        />
      );
    case "size":
      return line(
        (typed) => readSize(setting, typed),
        typeof held === "number" ? sizeText(held) : text,
        sizeText(typeof unset === "number" ? unset : 10 * 1024 ** 3),
      );
    case "credential":
      // ONE THE FILE WRITES OUT ISN'T SENT, and what stands for it is no name to keep.
      return line(readCredential, held === REDACTED ? "" : text, "${NAME}");
    case "text":
      return line(
        (typed) => readText(setting, typed),
        text,
        unset === undefined ? "" : String(unset),
      );
  }
}

/** The units a length of time is typed in. */
const LENGTHS = ["days", "hours", "minutes"] as const;

function Editor<S>({
  setting,
  held,
  saveLabel = "Add change",
  onAdd,
  onClose,
  field,
}: EditorProps & { field: Field<S> }) {
  const label = settingLabel(setting.path);
  const id = `${useId()}-node-setting`;
  const [state, setState] = useState(field.open);
  // A FIELD THAT OPENS EMPTY MAY STAND FOR A VALUE that is never sent, a credential the file
  // writes out: only one that somebody emptied takes the setting out.
  const [touched, setTouched] = useState(false);
  const typed = field.read(state);
  const error = typed.ok ? undefined : typed.error;
  const same = !touched || (typed.ok && holds(held, typed.value));
  return (
    <SettingForm
      label={label}
      htmlFor={id}
      hint={marked(setting.description)}
      error={error}
      saveLabel={saveLabel}
      saveHeld={error ?? (same ? "Nothing is changed." : undefined)}
      onSave={() => typed.ok && onAdd(typed.value)}
      onCancel={onClose}
    >
      {({ describedBy }) =>
        field.draw({
          id,
          describedBy,
          state,
          set: (next) => {
            setTouched(true);
            setState(next);
          },
          error: error !== undefined,
        })
      }
    </SettingForm>
  );
}
