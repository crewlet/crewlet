/**
 * The chunk of MCP & tools: the servers the engine runs, every tool its agents
 * call, and the tool peek. No other Settings screen draws them, so they are a
 * chunk beside Settings', without which Settings' chunk would outgrow its
 * budget. See `app/lazyScreen.ts`.
 */

export { McpTools } from "./McpTools.tsx";
export { ToolPeek } from "./builtin/ToolPeek.tsx";
