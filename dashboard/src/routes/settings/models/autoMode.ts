import { HARNESS_FACTS } from "~/contract/harnesses.ts";

/**
 * Whether a model's coding runs work in its harness's own auto mode: as its entry writes it
 * (`auto_mode`), else wherever the engine turns one on (`config.LLMProvider.AutoModeOn`).
 */
export const autoModeOf = (harness: string, written?: unknown): boolean =>
  typeof written === "boolean" ? written : !!HARNESS_FACTS[harness]?.autoMode;
