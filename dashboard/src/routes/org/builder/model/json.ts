/**
 * JSON values: compared by meaning, copied, and edited without mutation.
 *
 * THE DRAFT IS THE ENGINE'S DOCUMENT, NOT A TYPED COPY OF IT. Every entity in
 * the builder carries its authored JSON verbatim, including keys this build
 * has never heard of, so the helpers here work on plain JSON rather than on
 * `ConfigRole` fields. A typed copy would silently drop a key a newer engine
 * wrote, and the save would delete it.
 *
 * ABSENT AND `undefined` ARE THE SAME THING, deliberately. An operation records
 * "this field was not set" as an omitted `before`, and a JSON round trip (the
 * persisted log) drops an `undefined` property on the way out. Treating the two
 * spellings as one value is what lets a log replay identically after
 * `JSON.parse(JSON.stringify(log))`. `null` stays a value of its own: the
 * engine writes `enabled: null` for a toggle that is explicitly unset.
 *
 * Every edit returns a new object and shares every branch it did not touch, so
 * a draft replayed from its base keeps the base's untouched subtrees by
 * reference and an undo costs a replay rather than a deep copy per step.
 *
 * A KEY IS DATA, EVEN `__proto__`. `JSON.parse` gives a key of that name an
 * own property like any other, and a kept log is read back from storage every
 * script on the origin can write. Assigning such a key (`out[key] = value`)
 * sets the object's PROTOTYPE instead: the key vanishes from what is sent,
 * while every read of the object (`data.kind`) quietly answers from the value
 * it smuggled in, so the builder would show and review a seat the save does
 * not describe. So values are defined as own properties and read only from
 * own properties, never through the prototype chain.
 */

/** A JSON value as `JSON.parse` produces it. */
export type Json = null | boolean | number | string | Json[] | { [key: string]: Json };

/** A plain JSON object, open to any key. */
export type JsonRecord = Record<string, unknown>;

/** Whether a value is a plain object (not an array, not null). */
export function isRecord(value: unknown): value is JsonRecord {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/**
 * Structural equality with JSON semantics: key order does not matter, and a
 * property holding `undefined` equals a missing one.
 */
export function jsonEqual(a: unknown, b: unknown): boolean {
  if (a === b) return true;
  if (a === undefined || b === undefined) return false;
  if (Array.isArray(a)) {
    if (!Array.isArray(b) || a.length !== b.length) return false;
    for (let i = 0; i < a.length; i++) if (!jsonEqual(a[i], b[i])) return false;
    return true;
  }
  if (isRecord(a)) {
    if (!isRecord(b)) return false;
    const keys = new Set([...Object.keys(a), ...Object.keys(b)]);
    for (const key of keys) if (!jsonEqual(ownValue(a, key), ownValue(b, key))) return false;
    return true;
  }
  return false;
}

/**
 * A deep copy of a JSON value with every `undefined` property removed.
 *
 * Used where a value crosses from a caller into the model (a fetched document)
 * or from the model into an operation payload, so nothing the model holds can
 * be mutated behind its back by the object it was built from.
 */
export function cloneJson<T>(value: T): T {
  if (Array.isArray(value)) return value.map((v) => cloneJson(v)) as T;
  if (isRecord(value)) {
    const out: JsonRecord = {};
    for (const [key, v] of Object.entries(value)) {
      if (v !== undefined) defineOwn(out, key, cloneJson(v));
    }
    return out as T;
  }
  return value;
}

/** Sets `key` as an own, enumerable property, whatever its name (see the module doc). */
function defineOwn(record: JsonRecord, key: string, value: unknown): void {
  Object.defineProperty(record, key, {
    value,
    enumerable: true,
    writable: true,
    configurable: true,
  });
}

/** A record's own value at `key`, never one inherited through its prototype. */
function ownValue(record: JsonRecord, key: string): unknown {
  return Object.hasOwn(record, key) ? record[key] : undefined;
}

/** One step into a value: an object's key, or a list's index. */
type Step = string | number;

const stepInto = (value: unknown, step: Step): unknown =>
  typeof step === "number"
    ? Array.isArray(value)
      ? value[step]
      : undefined
    : isRecord(value)
      ? ownValue(value, step)
      : undefined;

/** The value at a path inside nested objects and lists, or `undefined` when any step is absent. */
export function getPath(value: unknown, path: readonly Step[]): unknown {
  return path.reduce(stepInto, value);
}

/** A copy of `value` with what stands at `path` replaced; `value` itself where nothing does. */
export function replacePath<T>(value: T, path: readonly Step[], to: unknown): T {
  const [head, ...rest] = path;
  if (head === undefined) return to as T;
  const child = stepInto(value, head);
  if (child === undefined) return value;
  const next = replacePath(child, rest, to);
  if (next === child) return value;
  if (Array.isArray(value)) return value.with(head as number, next) as T;
  const out = { ...value };
  defineOwn(out as JsonRecord, String(head), next);
  return out;
}

/**
 * A copy of `record` with the value at `path` replaced, or removed when `value`
 * is `undefined`.
 *
 * Setting creates the objects on the way. Removing PRUNES the objects the
 * removal emptied: clearing the only key of a seat's `integrations.slack`
 * leaves no `integrations: { slack: {} }` behind, because an empty block is
 * not "the same document minus one field" to the engine (an empty Slack block
 * still decodes as a block) and it would show up as an edit nobody made.
 */
export function setPath(record: JsonRecord, path: readonly string[], value: unknown): JsonRecord {
  if (path.length === 0) throw new RangeError("setPath: the path is empty");
  const [head, ...rest] = path as [string, ...string[]];
  if (rest.length === 0) {
    if (value === undefined) {
      if (!Object.hasOwn(record, head)) return record;
      const out = { ...record };
      delete out[head];
      return out;
    }
    return { ...record, [head]: value };
  }
  const child = ownValue(record, head);
  if (!isRecord(child)) {
    if (value === undefined) return record;
    return { ...record, [head]: setPath({}, rest, value) };
  }
  const next = setPath(child, rest, value);
  if (next === child) return record;
  if (value === undefined && Object.keys(next).length === 0) {
    const out = { ...record };
    delete out[head];
    return out;
  }
  return { ...record, [head]: next };
}

/**
 * The JSON merge patch (RFC 7396) from one value to another, down to the keys
 * that changed, with `null` for a removed one; `undefined` when nothing did.
 */
export function mergeDiff(before: unknown, after: unknown): unknown {
  if (jsonEqual(before, after)) return undefined;
  if (!isRecord(before) || !isRecord(after)) return after === undefined ? null : after;
  const patch: JsonRecord = {};
  for (const key of new Set([...Object.keys(before), ...Object.keys(after)])) {
    const changed = mergeDiff(ownValue(before, key), ownValue(after, key));
    if (changed !== undefined) defineOwn(patch, key, changed);
  }
  return patch;
}
