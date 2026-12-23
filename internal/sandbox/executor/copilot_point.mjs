// Where the box's Copilot CLI compacts a continued session, read by the one
// extension of a session opened for the question, which no prompt is ever sent
// (copilotpoint.go). One JSON object, written whole to the file the engine
// names in the placeholder's place:
//
//   point    the tokens Copilot starts compacting at
//   model    the model it answered for, by the name it goes by
//   tier     the context size that model is held to, where one was chosen
//   window   the tokens of its whole context, where Copilot lists them
//   prompt   the tokens of a prompt Copilot lists it as taking
//   hosted   whether GitHub serves it
//   own      the tokens of a prompt the person's providers file gives it
//   why      why there is no answer, in place of the others
import { readFileSync, renameSync, writeFileSync } from "node:fs"
import { joinSession } from "@microsoft/copilot-sdk/extension"

const answer = "__CREWLET_POINT_ANSWER__"

// own is what the providers file of the question's home, the person's, gives the
// model Copilot calls by name; undefined where there is none or it gives none.
const own = (name) => {
  try {
    const { models } = JSON.parse(readFileSync(new URL("../../providers.json", import.meta.url), "utf8"))
    const model = models.find(({ provider, id }) => `${provider}/${id}` === name)
    return model?.maxPromptTokens ?? model?.capabilities?.limits?.max_prompt_tokens
  } catch {
    return undefined
  }
}

async function ask(session) {
  // BEFORE THE TOOLS ARE READ, Copilot says nothing of a session that has sent
  // no prompt (measured on 1.0.129).
  await session.rpc.tools.initializeAndValidate()
  // Zeros ask for the session's own limits.
  const { contextInfo } = await session.rpc.metadata.contextInfo({ promptTokenLimit: 0, outputTokenLimit: 0 })
  const { modelId, contextTier } = await session.rpc.model.getCurrent()
  const { list } = await session.rpc.model.list()
  const model = list.find(({ id }) => id === modelId)
  const { max_context_window_tokens: window, max_prompt_tokens: prompt } = model?.capabilities?.limits ?? {}
  return { point: contextInfo?.compactionThreshold, model: modelId, tier: contextTier, window, prompt,
    hosted: model?.provider?.kind === "copilot", own: own(modelId) }
}

const said = await joinSession({}).then(ask).catch((error) => ({ why: String(error?.message ?? error) }))
writeFileSync(answer + ".tmp", JSON.stringify(said))
renameSync(answer + ".tmp", answer)
