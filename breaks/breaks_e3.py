# Planted mistakes over the engine's half of "agents go where their tools are": needs, lacks, the cells, the sign-ins, the alarm, /fleet.
E, L, RP, EP = (f"internal/engine/{n}.go" for n in ("seatneeds", "seatlacks", "runnerprobe", "epoch"))
EN, RUN, MA, NR, NS, NP, SB = (f"internal/engine/{n}.go" for n in ("engine", "run", "modelalarms", "noderemoval", "nodesight", "nodestop", "sandbox"))
ENG, HAR, BOX, EXE = "./internal/engine/", "./internal/providers/llm/harness/", "./internal/sandbox/", "./internal/sandbox/executor/"
Q, ST = "./internal/api/queries/", "./internal/statelog/"
H = "internal/providers/llm/harness/"
NEED, SETUP, INFORCE = "TestAnAgentNeedsWhatItsWorkRunsOn", "TestACompanysSetupBringsABoxItsPrograms", "TestTheSeatsOfTheCompanyInForceSayWhatTheyNeed"
SAYS, MISSED, BEFORE = "TestANodeSaysWhatItsMachineIsWithout", "TestWhatIsMissedForAMomentMovesNoAgent", "TestNoAgentIsTakenBeforeTheMachineIsRead"
WAITS, FOUND, ASKED = "TestAnAgentWaitsForANodeWithItsHarness", "TestAProgramIsFoundAsARunsShellFindsIt", "TestWhatARunFindsIsAskedOnceAProbe"
MOVED, SIGN, UNSERVED = "TestAnApplyAsksForPlacementExactlyWhenTheSeatsMoved", "TestAMissingSignInIsJudgedOnEveryNodeThatWouldRunTheModel", "TestAgentsThatNoNodeCanRunAreFoundByWhatTheirModelsRunIn"
REMOVE, OUTSIDE = "TestWhatRemovingANodeComesTo", "TestAMachineOutsideTheClusterTakesTheCompany"
OUTDOES, SPEAKS = "TestAnAnsweredCallOutdoesAReadingThatFindsNoSignIn", "TestAnAnswerSpeaksForTheSignInItWasGivenOn"
JOB, DIRECT, PROGRAM = "TestNoLaunchIsAnArgument", "TestADirectBoxFindsWhatTheEngineFinds", "TestEveryRunStartsTheProgramItsProfileNames"
NORUNTIME, SINCE, THROUGH = "TestAHostWithoutAContainerRuntimeRefusesItsBoxesAlone", "TestAContainerRuntimeInstalledSinceIsTheCells", "TestACellIsAskedThroughTheRuntimeItsBoxesAreMadeThrough"
FLEET, SAID = "TestTheFleetSaysWhatKeepsAnAgentFromEveryNode", "TestAgentsThatNoNodeCanRunAreSaidWithWhatIsMissing"
NUDGE = "	e.nudgeAdmission()\n}\n\n// has reports"
LOOP = "				p.latest.Store(probe(loopCtx))\n				e.lacks.path = nil\n			}\n			e.readLacks(loopCtx, of)\n"
BREAKS = [
 # what an agent needs
 ("a fallback's program needed", E, "		return members, members[:min(len(members), 1)]", "		return members, members", ENG, NEED),
 ("of a fleet the first's alone", E, "	}\n	return members, members\n}", "	}\n	return members, members[:min(len(members), 1)]\n}", ENG, NEED),
 ("the intake's needed of every agent", E, "ph == phase.Intake && !seat.Sandbox.DecidesIntake() || ", "", ENG, NEED),
 ("a box's program in a container", E, "	if cell == config.PlacementDirect && !bringsPrograms(", "	if !bringsPrograms(", ENG, NEED),
 ("a box's program that it may bring", E, "	if cell == config.PlacementDirect && !bringsPrograms(c, seat, declared) {", "	if cell == config.PlacementDirect {", ENG, NEED),
 ("an entry's own binary in its box", E, ("		if builtin, known := harnessprofile.Builtin(", "Named(string(builtin.Binary))"), ("		if _, known := harnessprofile.Builtin(", "Named(string(m.agent.Profile().Binary))"), ENG, NEED),
 ("the entry's sign-in for an agent's own", E, "		case !slices.ContainsFunc(run, func(m seatModel) bool { return signsItselfIn(c, seat, m.agent, declared) }):", "		default:", ENG, NEED),
 ("a server that the agent has not", E, "		if server.Grants(seat) {", "		if server.Command != \"\" {", ENG, NEED),
 ("a server over http by a command", E, "		if server.Kind() == config.TransportHTTP {\n			continue\n		}\n", "", ENG, NEED),
 ("the agent's setup steps alone", E, "boxSetup(c.defaultSetup(), seat.Sandbox)", "boxSetup(nil, seat.Sandbox)", ENG, SETUP),
 ("needs left off as the company is installed", EP, "		c.needs = e.seatNeeds(c)\n", "		_ = e.seatNeeds(c)\n", ENG, INFORCE + "|" + WAITS),
 ("needs without a model", E, "	if c == nil || c.Config == nil || c.Models == nil {", "	if c == nil || c.Config == nil {", ENG, INFORCE),
 ("needs left out of the seats placement reads", EN, ", Needs: c.needs[role.Handle()]", "", ENG, INFORCE + "|" + WAITS),
 ("an apply that moves only needs", EP, " ||\n			!old.Needs.Equal(s.Needs) {", " {", ENG, MOVED),
 # what the machine lacks
 ("nothing said at the first reading", L, "		if was && now.Sub(at) < goneAfter {", "		if !was || now.Sub(at) < goneAfter {", ENG, SAYS),
 ("looked at only where the cells are probed", RP, LOOP, "				p.latest.Store(probe(loopCtx))\n				e.lacks.path = nil\n				e.readLacks(loopCtx, of)\n			}\n", ENG, SAYS),
 ("gone by the probe before", RP, LOOP, "				e.readLacks(loopCtx, of)\n				p.latest.Store(probe(loopCtx))\n				e.lacks.path = nil\n			} else {\n				e.readLacks(loopCtx, of)\n			}\n", ENG, SAYS),
 ("a cell that an agent waits for asked for once a minute", RP, " || c != of || e.lacksProbed() {", " || c != of {", ENG, SAYS),
 ("the cells asked for at every reading", RP, " || c != of || e.lacksProbed() {", " || c != of || true {", ENG, MISSED),
 ("said at the first reading that misses it", L, "		if was && now.Sub(at) < goneAfter {", "		if was && at.Equal(now) {", ENG, MISSED),
 ("said on once it is back", L, "		if e.has(ctx, c, t) {\n", "		if e.has(ctx, c, t) && (!was || now.Sub(at) < goneAfter) {\n", ENG, MISSED),
 ("counted from when it was first asked for", L, "		if e.has(ctx, c, t) {\n", "		if e.has(ctx, c, t) && !was {\n", ENG, MISSED),
 ("a cell given as long as one probe", L, "	goneAfter = 2 * runnerProbeInterval", "	goneAfter = runnerProbeInterval", ENG, MISSED),
 ("admitted before a reading", L, "r == nil || r.of != e.Company() {", "r != nil && r.of != e.Company() {", ENG, BEFORE),
 ("admitted on the reading of the company before", L, "r == nil || r.of != e.Company() {", "r == nil {", ENG, BEFORE),
 ("no nudge once the machine is read", L, NUDGE, "}\n\n// has reports", ENG, BEFORE),
 ("the node has nothing to say of it", RUN, "		Lacks: e.seatLacks,\n", "", ENG, WAITS),
 ("found in a relative directory", L, "		if !filepath.IsAbs(dir) {", "		if false {", ENG, FOUND),
 ("found although nobody may run it", L, "		_, err := exec.LookPath(filepath.Join(dir, name))", "		_, err := filepath.EvalSymlinks(filepath.Join(dir, name))", ENG, FOUND),
 ("the engine's PATH for the shell's", L, "	if path == \"\" || strings.ContainsRune(name, filepath.Separator) {", "	if path != \"/\" {", ENG, FOUND),
 ("the shell asked at every reading", L, "	if l.path == nil {\n", "	if true {\n", ENG, ASKED),
 ("the shell never asked anew", RP, "				e.lacks.path = nil\n", "", ENG, ASKED),
 ("the shell asked where no agent has such a box", L, "	now := time.Now()\n	found := map", "	now := time.Now()\n	_ = e.boxPath(ctx)\n	found := map", ENG, ASKED),
 # who may run what, in the engine
 ("a removal that reads the placement alone", NR, "p.PlacesSeats() && p.Fit(seat) < placement.Unfit }", "p.PlacesSeats() && seat.Placement.Matches(p.ID, p.Labels) }", ENG, REMOVE),
 ("a removal that doesn't know what this node lacks", NS, "self: e.itself(),", "self: e.profile,", ENG, "TestAFleetsSightKnowsWhatTheNodeThatLooksLacks"),
 ("a stop that doesn't know what this node lacks", NP, "e.itself(), others)", "e.profile, others)", ENG, "TestWhereElseAnAgentMayRun"),
 ("a cluster's cell refused as it is built", SB, "			return sandbox.NoCell(fmt.Errorf(\"providers.sandbox.kubernetes: %w\", err)), nil", "			return nil, fmt.Errorf(\"providers.sandbox.kubernetes: %w\", err)", ENG, OUTSIDE),
 # the sign-in's alarm
 ("the judging node left out", MA, "	all[e.selfNode()] = e.itself()\n", "", ENG, SIGN + "|" + UNSERVED),
 ("a draining node is no home", MA, "		n.ID, n.Withdrawn = id, false\n", "		n.ID = id\n", ENG, SIGN + "|" + UNSERVED),
 ("a node that the agent passes over", MA, "			homes := plan.Homes(role.Handle())\n", "			homes := slices.Collect(maps.Keys(nodes))\n", ENG, SIGN),
 # the alarm of agents that no node can run
 ("its own presence row read for the judging node", MA, "	all[e.selfNode()] = e.itself()\n", "	all[e.selfNode()] = profiles[e.selfNode()]\n", ENG, UNSERVED),
 ("every model of the agent named", MA, "				if slices.Contains(things, thing) {", "				if len(things) > 0 {", ENG, UNSERVED),
 ("a missing sign-in counted", MA, "plan.Best(seat.Handle) != placement.Unfit {", "plan.Best(seat.Handle) < placement.Unsigned {", ENG, UNSERVED),
 ("the wait counted anew at each reading", MA, "		if !known {\n", "		if known || !known {\n", ENG, UNSERVED),
 ("a wait that ended counted on", MA, "	in.unserved = since\n", "	if in.unserved == nil {\n		in.unserved = since\n	}\n	maps.Copy(in.unserved, since)\n", ENG, UNSERVED),
 ("raised at once", "internal/statelog/alarmunserved.go", "u != nil && u.For < UnservedGrace", "u != nil && u.For < 0", ST, SAID),
 ("a fresh wait judged as none", "internal/statelog/alarms.go", "		}).unless(func(m ModelCondition) bool { return m.Unserved.fresh() }),\n", "		}).unless(func(m ModelCondition) bool { return false }),\n", ST, SAID),
 ("counted from the reading", "internal/statelog/alarms.go", "Since: now.Add(-m.Unserved.For)}, true", "Since: now}, true", ST, SAID),
 ("the nodes without saying of what", "internal/statelog/alarmunserved.go", "		lacks[i] = lack.Said + \" \" + words", "		lacks[i] = words", ST, SAID),
 # a model's sign-in
 ("gone by the reading alone", H + "readiness.go", "	if missing != nil && p.registry().vouched(p.key, p.signInRead()) {", "	if false {", HAR, OUTDOES),
 ("an answer kept past a refusal", H + "readiness.go", "	if llm.KindOf(err) == llm.KindAuth {\n		p.registry().vouch(p.key, \"\")\n	}\n", "", HAR, OUTDOES),
 ("an answer for whatever the files are now", H + "readiness.go", "func (p *Provider) signInRead() string { return string(p.SignInID()) + \" \" + p.LoginStamp() }", "func (p *Provider) signInRead() string { return \"read\" }", HAR, SPEAKS),
 # a direct box's programs
 ("a box handed no PATH of the engine's", "internal/sandbox/local_box.go", "	env[shellword.HostPathVar] = os.Getenv(\"PATH\")\n", "", BOX, DIRECT),
 ("the engine's PATH before the profile's", "internal/shellword/login.go", "const LoginPath = `PATH=\"$PATH${` + HostPathVar + `:+:$` + HostPathVar + `}\"; export PATH; `", "const LoginPath = `PATH=\"${` + HostPathVar + `:+$` + HostPathVar + `:}$PATH\"; export PATH; `", BOX, DIRECT),
 ("the engine's PATH out of the login shell", "internal/shellword/login.go", "Quote(LoginPath+`printf", "Quote(`printf", BOX, DIRECT),
 ("a job's shell without the engine's PATH", "internal/sandbox/executor/detached.go", "shellword.Quote(shellword.LoginPath+\". \"+", "shellword.Quote(\". \"+", EXE, JOB),
 ("a profile that names another program", "internal/providers/llm/harness/harnessprofile/profiles.yaml", "binary: codex\n", "binary: codex-cli\n", EXE, PROGRAM),
 # a cell that this machine cannot have
 ("the container cell refused as it is built", "internal/sandbox/local_box.go", "		cli.late = &lateRuntime{wanted: wanted}\n", "		return cli, err\n", BOX, NORUNTIME),
 ("looked for once the box's directory is made", "internal/sandbox/local.go", "	if err := l.cli.missing(); err != nil {\n		return nil, err\n	}\n	maker, err := l.maker()", "	maker, err := l.maker()", BOX, NORUNTIME),
 ("looked for as the cell is built alone", "internal/sandbox/local_box.go", "		found, err := ResolveContainerRuntime(r.wanted)\n		if err != nil {\n			return \"\", err\n		}\n		r.found = found\n", "		return \"\", exec.ErrNotFound\n", BOX, SINCE),
 ("looked for at every call", "internal/sandbox/local_box.go", "	if r.found == \"\" {", "	if true {", BOX, SINCE),
 ("the runtime looked for anew by the probe", "internal/sandbox/probe.go", "	if built, ok := cell.(*Local); ok {", "	if built, ok := cell.(*Local); ok && built == nil {", BOX, THROUGH),
 ("a node without seats says what is missing", "internal/engine/seatlacks.go", "if !e.profile.RunsSeats() {", "if false {", "./internal/engine/", "TestANodeWithoutSeatsLacksNothing"),
 ("a node without seats takes no reading", "internal/engine/seatlacks.go", "		e.lacks.latest.Store(&seatLacks{of: c})\n		return\n", "		return\n", "./internal/engine/", "TestANodeWithoutSeatsLacksNothing"),
 ("a box of a cell that the node can't have is no loss to its run", "internal/sandbox/nocell.go", 'fmt.Errorf("%w: %w", errRuntimeElsewhere, c.why)', 'fmt.Errorf("%w", c.why)', "./internal/sandbox/", "TestABoxInARuntimeOutOfReachIsALossThatIsSaid"),
 ("what a node lacks left off fleet_health", "internal/agent/builtin/healthtools.go", ", Lacks: append([]placement.Thing{}, profile.Lacks...),", ", Lacks: []placement.Thing{},", "./internal/agent/builtin/", "TestFleetHealthSaysWhatEachNodeLacks"),
 ("a node that lacks nothing says nothing of it", "internal/agent/builtin/healthtools.go", """`json:"lacks"`""", """`json:"lacks,omitempty"`""", "./internal/agent/builtin/", "TestFleetHealthSaysWhatEachNodeLacks"),
 # what /fleet says
 ("a seat judged by its placement alone", "internal/api/queries/fleet.go", "	plan := placement.Over(wanted, nodes)\n", "	bare := slices.Clone(nodes)\n	for i := range bare {\n		bare[i].Lacks = nil\n	}\n	plan := placement.Over(wanted, bare)\n", Q, FLEET),
 ("what nobody needs of a node said", "internal/api/queries/fleet.go", "		if by := needed[t]; len(by) > 0 {", "		if by := needed[t]; len(by) >= 0 {", Q, FLEET),
 ("who needs it though its placement leaves the node out", "internal/api/queries/fleet.go", "		if seat.Placement.Matches(node.ID, node.Labels) {\n			for _, t := range seat.Needs", "		if true {\n			for _, t := range seat.Needs", Q, FLEET),
 ("what the seat waits for left out", "internal/api/queries/fleet.go", "			row[\"waits_for\"] = on\n", "", Q, FLEET),
 ("waiting for a node that is there", "internal/api/queries/fleet.go", "			if !plan.Waits(seat, on) {", "			if on == \"\" {", Q, FLEET),
 ("a seat that somebody holds runs nowhere", "internal/api/queries/fleet.go", "		if claimed[seat.Handle] || best < placement.Unsigned {", "		if best < placement.Unsigned {", Q, FLEET),
 ("a tool keeps an agent away", "internal/seat/placement/needs.go", "	return inOrder(n.unsigned(lacks))\n", "	return inOrder(n.unsigned(lacks), among(n.Tools, lacks))\n", Q, FLEET),
]
