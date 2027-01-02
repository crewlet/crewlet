# Where the boxes that a node makes reach the fleet: asked for, tried from a container, and said.
MB, EN, CR, SB, CF, HA, CM = ("./internal/api/mcpbridge/", "./internal/engine/", "./internal/gitlet/checkrun/", "./internal/sandbox/",
                              "./internal/config/", "./internal/providers/llm/harness/", "./cmd/crewlet/")
RE, MP, BR = "internal/api/mcpbridge/reach.go", "internal/api/mcpbridge/mcpbridge.go", "internal/engine/boxreach.go"
ASKED, OURS, LATE = ("TestABoxIsSentToTheFleetsOwnAddressOnceItHasAnswered", "TestOnlyThisFleetsBridgeIsBelievedAtItsAddress",
                     "TestAFailedAskTakesNothingBackFromAnAnsweredOne")
NAMED, TOKEN = "TestWhatTheVariableNamesIsNeverAsked", "TestTheTokenOfAnAskIsGoodForAnAskAlone"
WHY, SERVES, READY = ("TestWhyARunReachesNoToolsIsSaidWithItsFix", "TestANodeAsksForTheFleetsAddressOnceItsOwnAPIServes",
                      "TestACellIsReadyOnceItsBoxesReachTheFleet")
OWN, STANDS, NONE = ("TestAContainersOwnWordCountsAtTheFleetsAddress", "TestWhatAContainerCameToStandsUntilAnotherSaysOtherwise",
                     "TestNoContainerIsMadeForAnAddressThatNoneDials")
GIT, UNREAD, ONCE = ("TestABoxReachesGitletAtTheFleetsAddressWhereEveryNodeBehindItServesIt", "TestAnUnreadListOfNodesTakesNoRepositoryFromARun",
                     "TestACellWithoutItsToolsIsSaidOnceACompany")
CHECK, LAUNCH, DIALS = "TestACheckoutGoesToTheFleetsOwnAddress", "TestALaunchBeforeTheFirstAskGetsItsGit", "TestALaunchDialsTheBridgeWhereItsCellReachesIt"
MODEL, LOOP, URL = ("TestACheckSaysWhereTheEntrysBoxesReachTheirTools", "TestALoopbackBindOnLinuxWarnsAContainerCompany",
                    "TestTheFleetsOwnAddressIsOneThatABoxMayReach")
GOESBY = "TestANodeAsksForNoAddressThatNoneOfItsBoxesGoesBy"
GB = "	return e.bridge.Reaches(cell == config.PlacementDirect) == \"\" || code && e.boxGitURL == \"\"\n"
BREAKS = [
 # the ask (mcpbridge)
 ("a box is sent there unasked", RE, "	if last := b.asked.Load(); last == nil || last.err != nil {\n", "	if last := b.asked.Load(); last != nil && last.err != nil {\n", MB, ASKED),
 ("and after an ask that failed", RE, "	if last := b.asked.Load(); last == nil || last.err != nil {\n", "	if last := b.asked.Load(); last == nil {\n", MB, ASKED),
 ("it is asked again once it has answered", RE, "	if b == nil || b.own == \"\" || b.Fleet() != \"\" {\n", "	if b == nil || b.own == \"\" {\n", MB, ASKED),
 ("the URL that failed is named", RE, "			err = dialled.Err\n", "			_ = dialled.Err\n", MB, ASKED),
 ("any 200 is believed", RE, "err == nil && len(want) > 0 && hmac.Equal(proof, want) {\n", "err == nil || len(want) > 0 && hmac.Equal(proof, want) {\n", MB, OURS),
 ("an empty proof is believed", RE, "err == nil && len(want) > 0 && hmac.Equal(proof, want) {\n", "err == nil && (len(proof) == 0 || hmac.Equal(proof, want)) {\n", MB, OURS),
 ("a redirect is followed", RE, "	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }\n", "", MB, OURS),
 ("whichever ask ends last counts", RE, "		if last != nil && last.err == nil {\n", "		if false && last != nil && last.err == nil {\n", MB, LATE),
 ("what the variable names is asked", RE, "	err := b.ask(ctx, client, b.own)\n", "	at := b.own\n	if b.base != \"\" {\n		at = b.base\n	}\n	err := b.ask(ctx, client, at)\n", MB, NAMED),
 ("the fleet's own goes before the variable's", MP, "	case b.base != \"\":\n		return b.base\n", "	case b.base != \"\" && b.Fleet() == \"\":\n		return b.base\n", MB, NAMED),
 ("an ask is answered for a run's token", RE, "subjectSep); subject != reachSubject {\n", "subjectSep); subject == \"\" {\n", MB, TOKEN),
 ("an ask's token lives an hour", RE, "	reachTTL = time.Minute\n", "	reachTTL = time.Hour\n", MB, TOKEN),
 # why a run reaches no tools (engine)
 ("a container goes by the host's listener", BR, "	direct := cell == config.PlacementDirect\n", "	direct := cell != config.PlacementKubernetes\n", EN, WHY),
 ("an address that hasn't answered counts", BR, "	case at != \"\":\n		return \"\", nil\n", "	case at != \"\" || unanswered != nil:\n		return \"\", nil\n", EN, WHY),
 ("a pod is given a loopback address", BR, "	case cell.OffHost() && httpx.LoopbackURL(at):\n", "	case false && cell.OffHost() && httpx.LoopbackURL(at):\n", EN, WHY),
 ("api.port 0 isn't said", BR, "	case noRoute:\n", "	case false && noRoute:\n", EN, WHY),
 ("api.port 0 isn't said first", BR, "	case noRoute:\n", "	case noRoute && at == \"\":\n", EN, WHY),
 ("a node asks at once whatever its roles", BR, "	if e.bridge == nil || e.profile.RunsIngress() && !e.reach.serves.Load() {\n", "	if e.bridge == nil {\n", EN, SERVES),
 ("the serving node waits for its next probe", BR, "	e.reach.serves.Store(true)\n	e.kickRunnerProbe()\n", "	e.reach.serves.Store(true)\n", EN, SERVES),
 ("the address is asked for whatever the cells", "internal/engine/runnerprobe.go", "		if !asked && e.goesByTheFleet(cell) {\n", "		if !asked {\n", EN, GOESBY),
 ("git isn't counted", BR, GB, "	_ = code\n	return e.bridge.Reaches(cell == config.PlacementDirect) == \"\"\n", EN, GOESBY),
 ("git is counted where the variable names it", BR, GB, "	return e.bridge.Reaches(cell == config.PlacementDirect) == \"\" || code\n", EN, GOESBY),
 ("the tools aren't counted", BR, GB, "	_ = cell\n	return code && e.boxGitURL == \"\"\n", EN, GOESBY),
 ("no probe asks", "internal/engine/runnerprobe.go", "		e.askFleet(ctx)\n", "		_ = e.askFleet\n", EN, READY),
 ("no container tries", "internal/engine/runnerprobe.go", "			e.tryFromContainer(ctx, c)\n", "			_ = e.tryFromContainer\n", EN, READY),
 ("a cell is ready whatever its boxes reach", "internal/engine/runnerprobe.go", "		if fix, why := unreached(p); why != nil {\n", "		if fix, why := unreached(p); false && why != nil {\n", EN, READY),
 ("what a cell lacks is said over why none starts", "internal/engine/runnerprobe.go", "		if !got.Ready {\n			return out\n		}\n", "		if _, why := unreached(p); !got.Ready && why == nil {\n			return out\n		}\n", EN, "TestACellWhoseBoxesReachNoToolsIsNotReady"),
 # a container's own word
 ("this host's word alone counts", BR, "	if tried := r.tried.Load(); tried != nil && cell == config.PlacementContainer {\n", "	if tried := r.tried.Load(); false && tried != nil && cell == config.PlacementContainer {\n", EN, OWN),
 ("a container's word counts for every box", BR, "	if tried := r.tried.Load(); tried != nil && cell == config.PlacementContainer {\n", "	if tried := r.tried.Load(); tried != nil {\n", EN, OWN),
 ("one is made with each probe", BR, "	if last.over || now.at.Sub(last.at) < runnerProbeInterval-lacksInterval {\n", "	if last.over {\n", EN, OWN),
 ("one is made once and no more", BR, "	if last.over || now.at.Sub(last.at) < runnerProbeInterval-lacksInterval {\n", "	if last.over || !last.at.IsZero() {\n", EN, OWN),
 ("one that got there is made again", BR, "	if last.over || now.at.Sub(last.at) < runnerProbeInterval-lacksInterval {\n", "	if now.at.Sub(last.at) < runnerProbeInterval-lacksInterval {\n", EN, OWN),
 ("one that couldn't be made didn't get through", BR, "	case err == nil:\n		now.why = fmt.Errorf(", "	case err == nil, got == \"\":\n		now.why = fmt.Errorf(", EN, OWN),
 ("one that couldn't be made takes the last word back", BR, "	now := containerTry{of: local, at: time.Now(), why: last.why}\n", "	now := containerTry{of: local, at: time.Now()}\n", EN, STANDS),
 ("its word stands for other settings", BR, "was != nil && reflect.DeepEqual(was.of, local) {\n", "was != nil && (true || reflect.DeepEqual(was.of, local)) {\n", EN, STANDS),
 ("its word stands for an image with no git", BR, "		now.over, now.why, err = true, nil, nil\n", "		now.over, err = true, nil\n", EN, STANDS),
 ("one is made whatever the variables name", BR, "	if fleet == \"\" || e.bridge.Reaches(false) != fleet && e.boxGitURL != \"\" || !e.startsContainers() {\n", "	if fleet == \"\" || !e.startsContainers() {\n", EN, NONE),
 ("one is made on a node that starts none", BR, "	if fleet == \"\" || e.bridge.Reaches(false) != fleet && e.boxGitURL != \"\" || !e.startsContainers() {\n", "	if fleet == \"\" || e.bridge.Reaches(false) != fleet && e.boxGitURL != \"\" {\n", EN, NONE),
 ("tools are judged where none dials", BR, "; why != nil || e.bridge.Reaches(false) != e.bridge.Fleet() {\n", "; why != nil {\n", EN, NONE),
 # Gitlet behind the address
 ("this node's own role decides", BR, "	code, err := e.gitletWithTheAPI(asking)\n", "	code, err := e.profile.Roles.Has(placement.RoleGitlet), error(nil)\n", EN, GIT),
 ("one Gitlet node is enough", BR, "		if !profile.Roles.Has(placement.RoleGitlet) {\n			return false, nil\n		}\n", "		if !profile.Roles.Has(placement.RoleGitlet) {\n			continue\n		}\n", EN, GIT),
 ("a node that serves no API counts", BR, "		if !ok || !profile.RunsIngress() {\n", "		if !ok {\n", EN, GIT),
 ("the fleet's own git goes before the variable's", BR, "	case e.boxGitURL != \"\":\n		return e.boxGitURL, nil\n", "	case e.boxGitURL != \"\" && fleet == \"\":\n		return e.boxGitURL, nil\n", EN, GIT),
 ("what a failed read answered is kept", BR, "	if err == nil {\n		e.reach.code.Store(code)\n	}\n", "	e.reach.code.Store(code)\n", EN, UNREAD),
 ("a list that can't be read is none", BR, "		return false, fmt.Errorf(\"engine: read the live nodes: %w\", err)\n", "		return false, nil\n", EN, UNREAD),
 # what is said, and when
 ("it is said with every probe", "internal/engine/advisories.go", "		e.reach.said[gap.cell] = true\n", "", EN, ONCE),
 ("it is said before the ask", "internal/engine/advisories.go", "if e.reach.said[gap.cell] || errors.Is(gap.why, mcpbridge.ErrNotAsked) {\n", "if e.reach.said[gap.cell] || false && errors.Is(gap.why, mcpbridge.ErrNotAsked) {\n", EN, ONCE),
 ("the next company isn't told", "internal/engine/advisories.go", "	if e.reach.saidOf != c {\n", "	if e.reach.saidOf == nil {\n", EN, ONCE),
 # launches, checkouts, checks of a model
 ("a checkout goes by the variable alone", "internal/engine/sandboxrepos.go", "	if _, err := e.boxGitBase(cell); err != nil {\n", "	if _, err := e.boxGitBase(cell); err != nil || e.boxGitURL == \"\" {\n", EN, CHECK),
 ("a launch leaves the ask to the probe", "internal/engine/boxgit.go", "		e.askFleet(ctx)\n", "", EN, LAUNCH),
 ("a run starts before the address has answered", "internal/engine/agentrun.go", "	if fix, why := e.toolsOutOfReach(config.Placement(cell)); why != nil {\n", "	if fix, why := e.toolsOutOfReach(config.Placement(cell)); why != nil && e.bridge.Unanswered() == nil {\n", EN, DIALS),
 ("the check of a model doesn't say it", "internal/engine/modelcheck.go", "		if fix, why := e.toolsOutOfReach(cell); why != nil {\n", "		if fix, why := e.toolsOutOfReach(cell); false && why != nil {\n", EN, MODEL),
 ("the check judges another cell", "internal/engine/modelcheck.go", "		if fix, why := e.toolsOutOfReach(cell); why != nil {\n", "		if fix, why := e.toolsOutOfReach(config.PlacementDirect); why != nil {\n", EN, MODEL),
 ("the check doesn't say whose address it is", "internal/engine/modelcheck.go", "		BridgeOwn:         at != \"\" && at == e.bridge.Fleet(),\n", "		BridgeOwn:         false,\n", EN, MODEL),
 ("the warning doesn't see the file's address", "internal/engine/containerreach.go", "	if !httpx.LoopbackHost(host) || FleetBoxURL(boot.API) != \"\" {\n", "	if !httpx.LoopbackHost(host) {\n", EN, LOOP),
 # the addresses as read
 ("people's address is a box's", "internal/engine/boxurl.go", "	base, err := sandbox.ParseBoxURL(api.WebhookBaseKey(), api.WebhookBase())\n", "	base, err := sandbox.ParseBoxURL(api.WebhookBaseKey(), api.ExternalBase())\n", EN, URL),
 ("a box is given a loopback address", "internal/engine/boxurl.go", "	if err != nil || httpx.LoopbackURL(base) {\n", "	if err != nil || false && httpx.LoopbackURL(base) {\n", EN, URL),
 ("Gitlet's address needs no route", "internal/engine/boxurl.go", "git.URL != \"\" && checkCodeBase(git.URL) == \"\" {\n", "false && git.URL != \"\" && checkCodeBase(git.URL) == \"\" {\n", EN, "TestABadBoxURLRefusesTheBoot"),
 # a change's checks
 ("a check is claimed with no address", "internal/gitlet/checkrun/runner.go", "	case bases == (Bases{}):\n", "	case false && bases == (Bases{}):\n", CR, "TestANodeWhoseBoxesReachNoGitletClaimsNoCheck"),
 ("why none is claimed isn't said", "internal/gitlet/checkrun/runner.go", "	case err != nil:\n		why = fmt.Sprintf(\"a check's box clones", "	case false && err != nil:\n		why = fmt.Sprintf(\"a check's box clones", CR, "TestANodeWhoseBoxesReachNoGitletClaimsNoCheck"),
 ("what isn't known yet is said", "internal/gitlet/checkrun/runner.go", "		return Bases{}, false // Not known yet, which is nothing to say.\n", "		why = \"it isn't known yet where a check's box reaches Gitlet\"\n", CR, "TestANodeWhoseBoxesReachNoGitletClaimsNoCheck"),
 ("the box isn't given the walk's", "internal/gitlet/checkrun/run.go", "	a := &attempt{r: r, c: c, bases: bases, claimed: claimed, stamped: stamped}\n", "	a := &attempt{r: r, c: c, claimed: claimed, stamped: stamped}\n", CR, "TestANodeWhoseBoxesReachNoGitletClaimsNoCheck"),
 # in the box
 ("a run with no git isn't told", "internal/sandbox/clone.go", "`\"${` + GitURLVar + `:?` + noGitWords + `}\"/`", "`\"$` + GitURLVar + `\"/`", SB, "TestACloneInARunWithNoGitSaysSo"),
 ("a name with no address isn't told apart", "internal/sandbox/reach.go", "	case strings.Contains(said, noAddress):\n", "	case false && strings.Contains(said, noAddress):\n", SB, "TestOnlyAConnectionDecidesWhatIsReached"),
 # the settings file's listeners, the doctor
 ("another node's public port is taken here", "internal/config/bootstrap.go", "	if ingress && b.API.Public.Port > 0 {\n", "	if b.API.Public.Port > 0 {\n", CF, "TestAPublicListenerAnotherNodeBindsTakesNoPortHere"),
 ("a direct box's gap isn't said", "internal/providers/llm/harness/doctor.go", "	case opts.BridgeGap != \"\":\n", "	case opts.BridgeGap != \"\" && opts.Cell != directCell:\n", HA, "TestDoctorReportsWhyARunningNodeRefusesTheEntrysLaunches"),
 ("the gap is no problem", "internal/providers/llm/harness/doctor.go", "		problems = append(problems, fmt.Sprintf(\n			\"this node refuses every launch on providers.llm.%s: %s\", p.key, opts.BridgeGap))\n", "", HA, "TestDoctorReportsWhyARunningNodeRefusesTheEntrysLaunches"),
 ("the doctor doesn't say whose address it is", "internal/providers/llm/harness/doctor.go", "		if opts.BridgeOwn {\n", "		if false && opts.BridgeOwn {\n", HA, "TestDoctorSaysThatABoxDialsTheFleetsOwnAddress"),
 ("the doctor reads the variable alone", "cmd/crewlet/llm.go", "cmp.Or(bridge.URL, fleet),\n", "cmp.Or(bridge.URL, \"\"),\n", CM, "TestTheLLMDoctorKnowsTheFleetsOwnAddress"),
 ("the doctor puts the file's address first", "cmd/crewlet/llm.go", "cmp.Or(bridge.URL, fleet),\n", "cmp.Or(fleet, bridge.URL),\n", CM, "TestTheLLMDoctorKnowsTheFleetsOwnAddress"),
 ("nobody says that the API serves", "cmd/crewlet/main.go", "	e.APIServes()\n", "", CM, "TestServingTheAPIHasTheNodeAskForTheFleetsAddress"),
]
