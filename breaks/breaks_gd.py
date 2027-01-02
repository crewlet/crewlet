# The company's data onto three servers, on the page of the nodes: planted mistakes.
T, N, A, L = "dashboard/src/routes/settings/FleetGrowth.tsx", "dashboard/src/lib/fleetGrowth.ts", "dashboard/src/routes/settings/Audit.tsx", "dashboard/src/routes/settings/useFleet.ts"
TT, NT, AT = "src/routes/settings/FleetGrowth.test.tsx", "src/lib/fleetGrowth.test.ts", "src/routes/settings/Audit.test.tsx"
SAID, MOVES, WAY, TWO, WHY, FOLLOWED, NOTHING = "is said, and can be changed once two more servers are there", "moves once somebody has read what that takes", "doesn't move while something is in the way", \
    "goes onto the two that somebody chose", "says why the engine wouldn't begin", "is followed, and called off", "says why nothing came of it"
ALONE, COULD, STEPS = "is one server alone, or nobody", "can be kept by those that only run agents", "is said step by step"
BREAKS = [
 ("offered with one server beside", T, "from.length >= GROWS_BY && (", "from.length >= 1 && (", TT, SAID),
 ("nobody is told to add two", T, "{from.length < GROWS_BY && \" Add two servers first.\"}", "", TT, SAID),
 ("said of three that keep it", N, "return one && others.length === 0 && one.broker === \"member\" ? one : null;", "return one && one.broker === \"member\" ? one : null;", TT, SAID),
 ("one begins with the look", T, "  if (look) {\n", "  if (false) {\n", TT, MOVES),
 ("the warnings are left out", T, "...(ready ? said.warnings : []).map(", "...(ready ? said.warnings.slice(1) : []).map(", TT, MOVES),
 ("confirmed with another's name", T, "confirm: keeper, now:", "confirm: two[0], now:", TT, MOVES),
 ("nobody's wish not to wait is sent", T, "now: now ? \"true\" : undefined", "now: undefined", TT, MOVES),
 ("the dialog stays once it began", T, "    onTold();\n    onClose();\n  }\n\n  const items", "    onTold();\n  }\n\n  const items", TT, MOVES),
 ("begun with something in the way", T, "confirmDisabled={!ready}", "confirmDisabled={false}", TT, WAY),
 ("what is in the way isn't said", T, "...(said?.whys ?? []).map(", "...(said?.whys ?? []).slice(1).map(", TT, WAY),
 ("a warning beside what is in the way", T, "...(ready ? said.warnings : []).map(", "...(said?.warnings ?? []).map(", TT, WAY),
 ("looked at again as before", T, "    setWays(typed);\n", "", TT, WAY),
 ("an address that nobody typed", T, "    .filter(([, address]) => address.trim() !== \"\")\n", "", TT, WAY),
 ("an address with its blanks", T, "`${node}=${address.trim()}`", "`${node}=${address}`", TT, WAY),
 ("the first two are taken", T, "const chosen = from.length === GROWS_BY ? from : two;", "const chosen = from.length >= GROWS_BY ? from.slice(0, 2) : two;", TT, TWO),
 ("three can be chosen", T, "disabled={enough && !two.includes(node)}", "disabled={false}", TT, TWO),
 ("looked at with one", T, "const enough = two.length === GROWS_BY;", "const enough = two.length >= 1;", TT, TWO),
 ("a refusal says nothing", T, "outcome={why && <OrderRefusal refused={why} />}", "outcome={why && null}", TT, WHY),
 ("the dialog stays once it is called off", T, "<CallOffDialog growth={growth} onTold={onTold} onClose={() => setAsking(false)} />", "<CallOffDialog growth={growth} onTold={onTold} onClose={() => setAsking(true)} />", TT, FOLLOWED),
 ("another can be begun meanwhile", T, "if (!keeper || (growth && isGrowing(growth))) return null;", "if (!keeper) return null;", TT, FOLLOWED),
 ("nobody is told who asked", T, "            Asked for by {who}, {relTime(growth.at, now)}.\n", "            {relTime(growth.at, now)}.\n", TT, FOLLOWED),
 ("nor why nothing came of it", T, "came to nothing: {growth.why}.", "came to nothing.", TT, NOTHING),
 ("one on a broker of the company's own", N, " && one.broker === \"member\" ? one : null;", " ? one : null;", NT, ALONE),
 ("the first of several", N, "return one && others.length === 0 &&", "return one &&", NT, ALONE),
 ("the one that has it is offered", N, "!keepsData(n) && n.broker === \"leaf\"", "n.broker !== \"client\"", NT, COULD),
 ("one that is being removed is offered", N, "r.node === id && r.step !== \"returning\"", "r.node === id && r.step === \"gone\"", NT, COULD),
 ("one that somebody has back is held back", N, "r.node === id && r.step !== \"returning\"", "r.node === id", NT, COULD),
 ("nothing of what it waits for", N, "the company works on.${waits}", "the company works on.", NT, STEPS),
 ("nor while it moves", N, "until all three have it.${waits}", "until all three have it.", NT, STEPS),
 ("nor of why it failed", N, "alone: ${g.why}.`", "alone.`", NT, STEPS),
 ("the one that had it gets ready", N, "${andList(othersOf(g))} get ready", "${andList(g.servers.map((s) => s.node))} get ready", NT, STEPS),
 ("the engine's word in the audit", A, "action === \"grow\" || action === \"stay_alone\"", "action === \"grow\"", AT, "a node told to stay_alone is a row about the company's data"),
 ("and for the other", A, "action === \"grow\" || action === \"stay_alone\"", "action === \"stay_alone\"", AT, "a node told to grow is a row about the company's data"),
]
