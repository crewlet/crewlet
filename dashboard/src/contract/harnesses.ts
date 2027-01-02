/** What each built-in harness's profile says about adding a model on it: a module of its own,
 * so only Settings › Models & Fleets loads it. */

/** How a model on a harness can sign in: a key (or a provider's key in `env`), a host login, a token, a device code or a cloud. */
type HarnessSignIn = "api-key" | "host-login" | "token" | "device" | "cloud";

/** What the engine's built-in profile of one harness says about adding a model on it. */
interface HarnessFacts {
  /** The executable it runs as. */
  binary: string;
  /** The sign-ins the engine runs for the harness, in the order offered. */
  signIns: readonly HarnessSignIn[];
  /** The variable its key goes in under `auth.mode: api-key`. */
  keyEnv?: string;
  /** The key variable is one other vendors' keys go in too, so a model names its own secret. */
  keyShared?: boolean;
  /** It reads a provider's key from the entry's `env` (`env_sign_in`). */
  providerKeys?: boolean;
  /** `crewlet llm login` runs its own login (`command`), or adopts one made with the harness (`adopt`). */
  login?: "command" | "adopt";
  /** The engine can run it with no web tools (`overrides.web_tools: denied`). */
  webDeniable?: boolean;
  /** The engine turns on its own auto mode in a coding run, unless the model says `auto_mode: false`. */
  autoMode?: boolean;
  /** Ask Crewlet can run on it: web denied, it keeps no tool of its own. */
  assistant?: boolean;
  /** Its reasoning effort levels, lowest first; empty where it has no setting the engine passes. */
  efforts: readonly string[];
  /** Why it has no effort setting the engine passes. */
  effortNote?: string;
}

/** Every built-in harness bar `custom`, as its profile reads, so the wizard offers only what the
 * engine runs (held by `internal/config.TestTheModelsScreenKnowsEveryHarnessAsItsProfileReads`). */
export const HARNESS_FACTS: Readonly<Record<string, HarnessFacts>> = {
  "claude-code": {
    binary: "claude",
    webDeniable: true,
    autoMode: true,
    assistant: true,
    signIns: ["api-key", "host-login", "token", "cloud"],
    keyEnv: "ANTHROPIC_API_KEY",
    login: "command",
    efforts: ["low", "medium", "high", "xhigh", "max"],
  },
  codex: {
    binary: "codex",
    webDeniable: true,
    signIns: ["api-key", "device", "host-login"],
    keyEnv: "CODEX_API_KEY",
    login: "command",
    efforts: ["none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent"],
  },
  opencode: {
    binary: "opencode",
    webDeniable: true,
    assistant: true,
    signIns: ["api-key", "host-login"],
    providerKeys: true,
    login: "command",
    efforts: ["none", "minimal", "low", "medium", "high", "xhigh", "max"],
  },
  "qwen-code": {
    binary: "qwen",
    signIns: ["api-key", "host-login"],
    keyEnv: "OPENAI_API_KEY",
    keyShared: true,
    login: "adopt",
    efforts: [],
    effortNote:
      "Qwen Code reads its reasoning effort only from its own settings file, which the engine writes for each call",
  },
  copilot: {
    binary: "copilot",
    webDeniable: true,
    signIns: ["api-key", "host-login"],
    keyEnv: "COPILOT_GITHUB_TOKEN",
    login: "command",
    efforts: ["none", "minimal", "low", "medium", "high", "xhigh", "max"],
  },
  grok: {
    binary: "grok",
    signIns: ["api-key", "host-login"],
    keyEnv: "XAI_API_KEY",
    login: "command",
    efforts: ["none", "minimal", "low", "medium", "high", "xhigh", "max"],
  },
  "muse-code": {
    binary: "muse",
    signIns: ["api-key", "host-login"],
    keyEnv: "META_API_KEY",
    login: "command",
    efforts: ["minimal", "low", "medium", "high", "xhigh", "max"],
  },
  "kimi-code": {
    binary: "kimi",
    webDeniable: true,
    signIns: ["api-key", "host-login"],
    keyEnv: "KIMI_MODEL_API_KEY",
    login: "command",
    efforts: ["low", "medium", "high", "xhigh", "max"],
  },
  hermes: {
    binary: "hermes",
    signIns: ["api-key", "host-login"],
    providerKeys: true,
    login: "command",
    efforts: ["none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"],
  },
  "antigravity-cli": {
    binary: "agy",
    webDeniable: true,
    signIns: ["api-key", "host-login"],
    keyEnv: "GEMINI_API_KEY",
    login: "adopt",
    efforts: ["none", "low", "medium", "high", "xhigh", "max"],
  },
  pi: {
    binary: "pi",
    webDeniable: true,
    assistant: true,
    signIns: ["api-key", "host-login"],
    providerKeys: true,
    login: "command",
    efforts: ["off", "minimal", "low", "medium", "high", "xhigh", "max"],
  },
};
