# The page a server joins on: planted mistakes.
T, N, L = "dashboard/src/routes/settings/NodeJoins.tsx", "dashboard/src/lib/nodeJoin.ts", "dashboard/src/routes/settings/useFleet.ts"
TT, NT = "src/routes/settings/NodeJoins.test.tsx", "src/lib/nodeJoin.test.ts"
LINE, NONE, LISTED, LETIN, TAKEN, ENDED, LOOKED = ("asks for a line, and shows it once", "says why there is none", "is listed with what tells it from another", "is let in under the name that somebody gives it",
    "that can't have its name says so", "is turned away, forgotten, or its line withdrawn", "is looked for every two seconds while it is about to ask")
TOLD, NAMED, SAYS = "is what its machine could tell of itself", "goes by its own name until it was let in under another", "has a sentence for each step"
MACHINE = "says which machine the line is for"
BREAKS = [
 ("the line is asked for as the dialog opens", T, "  return (\n    <Modal\n      open\n      size=\"md\"\n", "  useState(() => void ask());\n  return (\n    <Modal\n      open\n      size=\"md\"\n", TT, LINE),
 ("the code in the line's place", T, "value={made.command}", "value={made.code}", TT, LINE),
 ("a warning is left out", T, "{made.warnings.map((text) => (", "{made.warnings.slice(1).map((text) => (", TT, LINE),
 ("the list stays as it was once a line is made", T, "        setMade(body);\n        onTold();\n", "        setMade(body);\n", TT, LINE),
 ("the line stays on the page", T, "{adding && <AddServerDialog onTold={onTold} onClose={() => setAdding(false)} />}", "{adding && <AddServerDialog onTold={onTold} onClose={() => {}} />}", TT, LINE),
 ("a refusal says nothing", T, "  return { busy, write, outcome: refused && <OrderRefusal refused={refused} /> };\n", "  return { busy, write, outcome: refused && null };\n", TT, NONE),
 ("listed as the engine does", T, "    ...joins.filter(waitsForSomebody),\n    ...joins.filter((join) => !waitsForSomebody(join)),\n", "    ...joins,\n", TT, LISTED),
 ("one that was turned away is listed", T, "answer.joins.filter((join) => !isTurnedAway(join));", "answer.joins.filter((join) => !isTurnedAway(join) || true);", TT, LISTED),
 ("no characters in the list", T, "                <span className=\"nowrap\">{join.characters}</span>.\n", "", TT, LISTED),
 ("nor where it asked from", N, ", from ${join.from}.", ".", TT, LISTED),
 ("a list with nobody in it", T, "  if (joins.length === 0) return null;\n", "", TT, LISTED),
 ("no characters in the dialog", T, "        {join.characters}\n", "", TT, LETIN),
 ("the proposed name is sent", T, "          body: { node: id },\n", "          body: { node: join.node ?? id },\n", TT, LETIN),
 ("let in with no name", T, "confirmDisabled={id === \"\"}", "confirmDisabled={id === \"none\"}", TT, LETIN),
 ("a name with its blanks", T, "  const id = node.trim();\n", "  const id = node;\n", TT, LETIN),
 ("the list stays as it was once one is let in", T, "          message: joinSentence(is, now),\n        });\n        onTold();\n", "          message: joinSentence(is, now),\n        });\n", TT, LETIN),
 ("a refused name closes the dialog", T, "      setRefused(refusedBy(err, LOST));\n", "      done({} as T);\n      setRefused(refusedBy(err, LOST));\n", TT, TAKEN),
 ("every end is called the same", T, "      verb: \"Forget\",\n", "      verb: \"Turn away\",\n", TT, ENDED),
 ("nothing of the keys before", T, "      {hasSettings(join) && (\n", "      {hasSettings(join) && isUnused(join) && (\n", TT, ENDED),
 ("one that has its settings was turned away", T, "        const late = hasSettings(was) && !hasSettings(join);\n", "        const late = false && hasSettings(was);\n", TT, ENDED),
 ("the end is said of what the page read", T, "title: late ? `${joinName(was)} had its settings already` : ending(was).done,", "title: ending(join).done,", TT, ENDED),
 ("the list stays as it was once one ended", T, "          }),\n        });\n        onTold();\n        onClose();\n", "          }),\n        });\n        onClose();\n", TT, ENDED),
 ("read as seldom as one at rest", L, " || data.joins.some(comesSoon));", ");", TT, LOOKED),
 ("read as often for one that waits for somebody", N, "export const comesSoon = is(\"open\", \"approved\");", "export const comesSoon = is(\"open\", \"approved\", \"asked\");", TT, LOOKED),
 ("read as often for one with its settings", N, "export const comesSoon = is(\"open\", \"approved\");", "export const comesSoon = is(\"open\", \"approved\", \"given\");", TT, LOOKED),
 ("0 cores", N, "    cores > 0 && plural(cores, \"core\"),\n", "    plural(cores, \"core\"),\n", NT, TOLD),
 ("0 B", N, "    memory > 0 && fmtBytes(memory),\n", "    fmtBytes(memory),\n", NT, TOLD),
 ("a system by Go's name", N, "    [SYSTEMS[system] ?? system, arch]", "    [system, arch]", NT, TOLD),
 ("one that nobody knows as nothing", N, "    [SYSTEMS[system] ?? system, arch]", "    [SYSTEMS[system], arch]", NT, TOLD),
 ("called by the proposed name", N, "  return waitsForSomebody(join) ? own : join.node ||", "  return join.node ||", NT, NAMED),
 ("goes on with its own name", N, "  return waitsForSomebody(join) ? own : join.node || (isUnused(join) ? \"A new server\" : own);\n", "  return isUnused(join) ? \"A new server\" : own;\n", NT, NAMED),
 ("a step without words", N, "      return \"It was turned away.\";\n", "      return \"\";\n", NT, SAYS),
 # which machine the line is for
 ("either machine is the other", T, "            {made.installs ? (\n", "            {!made.installs ? (\n", TT, MACHINE),
 ("the processor is left out", T, "`It’s for Linux on ${made.installs}, and installs Crewlet there.`", "`It’s for Linux, and installs Crewlet there.`", TT, MACHINE),
]
