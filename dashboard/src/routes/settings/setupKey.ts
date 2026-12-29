/**
 * A key Crewlet made as an integration's setup was opened, for a setup nobody has finished
 * (`made_for` of a `/secrets` row): what it is for and what removing it does, in the same
 * words on its own answer and in the removal.
 */

import type { SecretRow } from "~/protocol/index.ts";

type Setup = NonNullable<SecretRow["made_for"]>;

/** The setup a key waits for: none once a field reads it, when the fields say what it is for. */
export function waitsFor(row: SecretRow | undefined, paths: string[] | null): Setup | null {
  return paths !== null && paths.length > 0 ? null : (row?.made_for ?? null);
}

/** What it is for. */
export const setupKeyIsFor = ({ name }: Setup): string =>
  `Crewlet made this key for the setup of ${name}, which isn’t finished.`;

/** Why it may go. */
export const setupKeyMayGo = ({ name }: Setup): string =>
  `You can remove it while ${name} isn’t connected: Crewlet makes a new one when the setup is opened again.`;

/** The one thing a removal undoes: what was already run or pasted at the app trusts this key. */
export const setupKeyWasRun = ({ title }: Setup): string =>
  `If you already used what the setup gave you for ${title}, use the new one there afterwards: the old one carries this key.`;
