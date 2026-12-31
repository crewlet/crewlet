/**
 * A form key as a draft path: lowercase, dotted where the key separates a
 * surface from its field (`ssh:servers` reads `ssh.servers`), and in the page
 * context's grammar.
 */
export function setupPath(key: string): string {
  const path = key
    .toLowerCase()
    .replace(/[:/]/g, ".")
    .replace(/[^a-z0-9_.]/g, "_");
  return (/^[a-z]/.test(path) ? path : `f_${path}`).slice(0, 64);
}
