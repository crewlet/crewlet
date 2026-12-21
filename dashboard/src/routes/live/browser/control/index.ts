/**
 * A seat's browser's controls as its panel loads them: one chunk, its sheet
 * with it, which `../controls.ts` fetches and nothing else imports, so a panel
 * whose browser cannot be taken is sent none of it.
 */
export { ControlLayer } from "./ControlLayer.tsx";
export { controlOf, keptControl } from "./store.ts";
