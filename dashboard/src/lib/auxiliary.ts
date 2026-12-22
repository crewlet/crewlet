/** An auxiliary call's purpose (an `auxiliary_spend` record's, OPEN) as a reader
 *  says it: `provider_probe` is "provider probe". */
export function purposeLabel(purpose: string): string {
  return purpose ? purpose.replaceAll("_", " ") : "auxiliary call";
}
