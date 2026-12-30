/**
 * What the question before an install says of each kind of thing a module asks
 * for, `{app}` standing for what people call the app and `{token}` for what an
 * agent signs in with there. `crewlet module add` asks in the same words
 * (`internal/module/asks`, `Asks.Says`).
 */
export const ASK_LINES = {
  hosts: "Sends requests to",
  links: "Shows links to",
  program: "Runs a program beside Crewlet, which can't read your files or secrets",
  accounts: "Makes an account at {app} for each agent you turn on",
  accounts_chosen: "Makes an account at {app} for each agent you give one of its own",
  as_company:
    "Has agents work at {app} with your company's account until you give them one of their own",
  box: "Signs each agent's own commands in to {app}",
  git: "Signs each agent's git in to",
  ends: "Cancels an agent's {token} at {app} once you turn the agent off or paste another",
  runs: "Writes a script for you to run at {app}, which sets it up",
  texts: "Gives you a text to paste at {app}, which sets it up",
  trips: "Sends you to {app} to approve each agent",
  sign_in: "Asks one person to sign in at {app} for the whole company",
  sign_in_optional: "Lets one person sign in at {app} for the whole company",
  spend: "Lets agents ask to spend money at {app}",
  atlas: "Adds what you have at {app} to the Atlas page",
  chat: "Can be your company's chat",
  chat_thread: "Reads threads for your agents",
  code_host: "Can be where your company's code lives",
  tracker: "Can be where your company's tasks are kept",
  knowledge: "Can be where your company's pages are kept",
} as const;
