/**
 * The company schema the engine generates (`schema/company.schema.json`), as
 * the builder's suites ask it. Imported by tests only.
 */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { repoRoot } from "~/test/engineFiles.ts";
import { isRecord } from "./model/json.ts";

type Node = Readonly<Record<string, unknown>>;

const root = JSON.parse(
  readFileSync(join(repoRoot(), "schema/company.schema.json"), "utf8"),
) as Node;
const defs = root.$defs as Readonly<Record<string, Node>>;

/** A node with its `$ref` followed. */
function resolved(node: Node): Node {
  if (typeof node.$ref !== "string") return node;
  const found = defs[node.$ref.replace("#/$defs/", "")];
  if (!found) throw new Error(`the schema names no ${node.$ref}`);
  return resolved(found);
}

/** The paths of `value`'s keys that the schema does not take, in document order. */
export function keysRefused(value: unknown, schema: Node = root, at = ""): string[] {
  const node = resolved(schema);
  const path = (key: string | number) => (at === "" ? String(key) : `${at}.${key}`);
  if (Array.isArray(value)) {
    const items = node.items;
    return isRecord(items) ? value.flatMap((v, i) => keysRefused(v, items, path(i))) : [];
  }
  if (!isRecord(value)) return [];
  // One of several shapes: the keys the closest of those taking a map refuses.
  if (Array.isArray(node.anyOf) && node.properties === undefined) {
    const maps = (node.anyOf as Node[]).map(resolved).filter((n) => n.properties !== undefined);
    const answers = maps.map((n) => keysRefused(value, n, at)).sort((a, b) => a.length - b.length);
    return answers[0] ?? [];
  }
  const properties = isRecord(node.properties) ? node.properties : {};
  return Object.entries(value).flatMap(([key, v]) => {
    const child = Object.hasOwn(properties, key) ? properties[key] : node.additionalProperties;
    if (child === false) return [path(key)];
    return isRecord(child) ? keysRefused(v, child, path(key)) : [];
  });
}

/** The GitLab roles a seat's `access_level` takes, as its description names them. */
export function gitLabRolesInSchema(): Record<string, string> {
  const level = (defs.RoleGitLab!.properties as Readonly<Record<string, Node>>).access_level!;
  return Object.fromEntries(
    [...String(level.description).matchAll(/(\d+) (\w+)/g)].map((m) => [m[1]!, m[2]!]),
  );
}
