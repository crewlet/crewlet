# A server joins with a code: the API, the command, the notice, the audit event, the settings' round trip.
API, CLI, NO, TY, QU, CFP, EN = "./internal/api/", "./cmd/crewlet/", "./internal/notice/", "./internal/events/types/", "./internal/api/queries/", "./internal/config/", "./internal/engine/"
FJ, JN, NJ, EV, AR, FQ, CH = ("internal/api/fleetjoins.go", "cmd/crewlet/join.go", "internal/notice/join.go", "internal/events/types/nodejoinacted.go", "internal/api/queries/advisorrun.go",
                              "internal/api/queries/fleet.go", "internal/api/queries/changes.go")
CA, AU, BS, LO, SV, MT = "internal/assistant/catalog/api.go", "internal/api/auth/auth.go", "internal/config/bootstrap.go", "internal/config/load.go", "internal/config/secretsvault.go", "internal/engine/maintenance.go"
TRUST, DECIDED, REFUSED, KNOWS = ("TestWhatAMachineThatJoinsCallsItselfIsAnOutsidersWord", "TestWhoJoinsIsDecidedAsItWasAsked", "TestEveryRefusalOfAJoinIsAnsweredAndRecordedAsItIs", "TestAMachineThatJoinsKnowsWhoAnswersIt")
ASKS, GOESON, BELIEVED, ENDS, THIRD, SILENCE = ("TestAMachineAsksUntilItIsLetIn", "TestTheSameLineGoesOnWhereItWasStopped", "TestOnlyTheCompanyIsBelieved", "TestARefusalOfTheCompanysEndsTheCommand",
                                                "TestAnUnknownCodeIsBelievedTheThirdTime", "TestAMachineGivesUpAfterADayOfSilence")
KEPT, HAS, WRONG, ONCE = "TestNoSettingsAreKeptThatThisMachineCannotGoBy", "TestAMachineWithSettingsAsksNobody", "TestALineThatIsPastedWrongIsRefusedAtOnce", "TestOneTroubleOfAMachineThatJoinsIsSaidOnce"
SAID, SUMM, FAILED = "TestAServerThatWaitsToJoinIsSaidWithItsCharacters", "TestARuntimeAuditRecordIsItsAuthors", "TestOnlyARefusedOrFailedCallIsMarkedFailed"
ADMINS, WINDOW, ROUND, VAULT = "TestAServerThatAsksToJoinTellsTheAdmins", "TestAWindowOfChangesIsTheOneAskedFor", "TestEverySettingOfANodeIsReadBackAsItWasWritten", "TestUnwrapLeavesTheKeyringInTodaysShape"
NAMES = "		if name != filepath.Base(name) || !filepath.IsLocal(name) || name == defaultBootstrapPath {\n"
BREAKS = [
 # what Ask Crewlet may trust
 ("a fleet with a machine is a colleague's", CA, "	\"/fleet\": {\"joins\", func(row any) bool { return cards.Lookup(row, \"machine\") != nil }},\n", "	\"/fleet\": {\"joins\", func(row any) bool { return false && cards.Lookup(row, \"machine\") != nil }},\n", API, TRUST),
 ("notices with a machine are a colleague's", CA, "cards.Text(cards.Lookup(row, \"class\")) == \"node_join_waiting\"\n", "cards.Text(cards.Lookup(row, \"class\")) == \"node_join\"\n", API, TRUST),
 ("any code makes the fleet an outsider's", CA, "func(row any) bool { return cards.Lookup(row, \"machine\") != nil }},\n", "func(row any) bool { return cards.Lookup(row, \"id\") != nil }},\n", API, TRUST),
 ("every notice is an outsider's", CA, "cards.Text(cards.Lookup(row, \"class\")) == \"node_join_waiting\"\n", "cards.Text(cards.Lookup(row, \"class\")) != \"\"\n", API, TRUST),
 # the routes
 ("the record holds the code", FJ, "Join: made.Join.ID}, http.StatusCreated", "Join: made.Code}, http.StatusCreated", API, DECIDED),
 ("it is let in under another id", FJ, "	is, err := a.nodeJoins.Approve(r.Context(), id, as.Node, by)\n", "	is, err := a.nodeJoins.Approve(r.Context(), id, id, by)\n", API, DECIDED),
 ("a body that says more is taken", FJ, "	if err = httpjson.DecodeStrict(raw, &as); err != nil {\n", "	if err = httpjson.DecodeStrict(raw, &as); err != nil && as.Node == \"\" {\n", API, DECIDED),
 ("an end is on record without how far it was", FJ, "Was: string(was.Step), Node: was.Node,\n", "Node: was.Node,\n", API, DECIDED),
 ("a yes is on record without the machine", FJ, "Node: as.Node, Machine: machineOf(is)}\n", "Node: as.Node}\n", API, DECIDED),
 ("the record has no address", FJ, "by.OperatorID, a.guard.Client(r)\n", "by.OperatorID, \"\"\n", API, DECIDED),
 ("two refusals are alike", FJ, "		return plainly(http.StatusConflict, httpjson.CodeJoinNodeTaken,", "		return plainly(http.StatusConflict, httpjson.CodeJoinNotWaiting,", API, REFUSED),
 ("why no settings can be made isn't said", FJ, "\"no settings can be made for another server here: \"+none.Why.Error(),\n", "\"no settings can be made for another server here\"+none.Why.Error()[:0],\n", API, REFUSED),
 ("what to do isn't said", FJ, "Fields: httpjson.Detail{\"hint\": hint}}\n", "Fields: httpjson.Detail{\"hint\": hint[:0]}}\n", API, REFUSED),
 ("what nobody answered is refused", FJ, "		record.Outcome = types.AuditUnknown\n", "		record.Outcome, record.Refusal = types.AuditRefused, string(refusal.Code)\n", API, REFUSED),
 ("a fault is refused", FJ, "	case refusal.Status != http.StatusInternalServerError:\n", "	case refusal.Status != 0:\n", API, REFUSED),
 ("what was pasted for an id is kept", FJ, "	if !nodejoin.ValidID(id) {\n		return \"\"\n	}\n	return id\n", "	if !nodejoin.ValidID(id) {\n		return id\n	}\n	return id\n", API, REFUSED),
 ("what was pasted for a node is kept", FJ, "		record.Node = \"\" // It may be anything that somebody pasted.\n", "		record.Was = \"\"\n", API, REFUSED),
 ("a machine needs a token", AU, "TripPrefix, nodejoin.AskPath,\n", "TripPrefix, nodejoin.AskPath + \"other/\",\n", API, KNOWS),
 ("it is signed for another status", FJ, "	signature := reply.Signs(answer.status, answer.body.Bytes())\n", "	signature := reply.Signs(http.StatusOK, answer.body.Bytes())\n", API, KNOWS),
 ("it is signed without the body", FJ, "	signature := reply.Signs(answer.status, answer.body.Bytes())\n", "	signature := reply.Signs(answer.status, nil)\n", API, KNOWS),
 ("a refusal isn't signed", FJ, "	if signature != \"\" {\n", "	if signature != \"\" && err == nil {\n", API, KNOWS),
 ("the engine hears another path", FJ, "		Method: r.Method, Path: r.URL.Path, Body: body, From: from})\n", "		Method: r.Method, Path: nodejoin.AskPath, Body: body, From: from})\n", API, KNOWS),
 ("whoever asks has a signature", FJ, "	if signature != \"\" {\n", "	if signature == \"\" {\n		signature = \"none\"\n	}\n	if signature != \"\" {\n", API, KNOWS),
 ("a machine says as much as it likes", FJ, "	body, err := httpjson.ReadBody(w, r, nodejoin.MaxAskBytes)\n", "	body, err := httpjson.ReadBody(w, r, nodejoin.MaxAskBytes<<4)\n", API, KNOWS),
 # the command
 ("it asks with a new key each time", JN, "	j.ask.Nonce = nodejoin.NewNonce()\n", "	j.ask.Nonce = nodejoin.NewNonce()\n	if other, otherErr := nodejoin.NewKey(); otherErr == nil {\n		j.ask.Key = other.Public()\n	}\n", CLI, ASKS),
 ("it has one nonce", JN, "	j.ask.Nonce = nodejoin.NewNonce()\n", "	j.ask.Nonce = cmp.Or(j.ask.Nonce, nodejoin.NewNonce())\n", CLI, ASKS),
 ("it says again that it waits", JN, "			if !waiting {\n", "			if !waiting || true {\n", CLI, ASKS),
 ("its key stays", JN, "	if err := os.Remove(filepath.Join(j.dir, joinKeyFile)); err != nil {\n", "	if err := error(nil); err != nil {\n", CLI, ASKS),
 ("the settings have the umask's mode", JN, "	if err := hostbox.ReplaceFile(j.settings(), strings.NewReader(given.File)); err != nil {\n", "	if err := os.WriteFile(j.settings(), []byte(given.File), 0o644); err != nil {\n", CLI, ASKS),
 ("a file beside them has the umask's mode", JN, "		if err := hostbox.ReplaceFile(filepath.Join(j.dir, name), bytes.NewReader(given.Beside[name])); err != nil {\n", "		if err := os.WriteFile(filepath.Join(j.dir, name), given.Beside[name], 0o644); err != nil {\n", CLI, ASKS),
 ("its key is kept nowhere", JN, "	if err := hostbox.ReplaceFile(path, bytes.NewReader(raw)); err != nil {\n", "	if err := error(nil); err != nil {\n", CLI, GOESON),
 ("whoever answers is believed", JN, "	signed := nodejoin.Signed(resp.Header.Get(nodejoin.Header), j.code.Answers(asked, resp.StatusCode, said))\n", "	signed := nodejoin.Signed(resp.Header.Get(nodejoin.Header), j.code.Answers(asked, resp.StatusCode, said)) || httpjson.Marked(resp.Header)\n", CLI, BELIEVED),
 ("anybody's refusal ends it", JN, "signed && refused && refusal.Status < http.StatusInternalServerError:\n", "refused && refusal.Status < http.StatusInternalServerError:\n", CLI, THIRD),
 ("whatever comes back unsigned ends it", JN, "		case err != nil && time.Since(heard) > joinPatience:\n", "		case err != nil && (!signed || time.Since(heard) > joinPatience):\n", CLI, BELIEVED),
 ("what nobody signed is repeated", JN, "		return nodejoin.Answer{}, false, fmt.Errorf(\"what came back isn't as the company signed it, so something between this machine and %s \"+\n			\"changes it\", j.address)\n", "		return nodejoin.Answer{}, false, fmt.Errorf(\"what came back isn't as the company signed it: %s\", said)\n", CLI, BELIEVED),
 ("it goes where it is sent", JN, "	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }\n", "	client.CheckRedirect = nil\n", CLI, BELIEVED),
 ("one trouble is said each time", JN, "				last = why\n", "				last = why[:0]\n", CLI, BELIEVED),
 ("it goes on after a refusal", JN, "		case unknown == joinAsksAnew, signed && refused && refusal.Status < http.StatusInternalServerError:\n", "		case unknown == joinAsksAnew:\n", CLI, ENDS),
 ("it ends where the store is away", JN, "signed && refused && refusal.Status < http.StatusInternalServerError:\n", "signed && refused:\n", CLI, ENDS),
 ("it asks after it was turned away", JN, "		case answer.Step == nodejoin.Refused:\n", "		case false && answer.Step == nodejoin.Refused:\n", CLI, ENDS),
 ("an unknown code is believed at once", JN, "		case unknown == joinAsksAnew,", "		case unknown == 1,", CLI, THIRD),
 ("an unknown code is never believed", JN, "		case unknown == joinAsksAnew,", "		case unknown == joinAsksAnew*1000,", CLI, THIRD),
 ("unknown ones are counted across answers", JN, "			unknown = 0 // Only a code that no node knows is refused unsigned ([joiner.asks]).\n", "			unknown-- // Only a code that no node knows is refused unsigned ([joiner.asks]).\n", CLI, THIRD),
 ("the day counts from the start", JN, "		if signed {\n			heard = time.Now()\n		}\n", "		if false && signed {\n			heard = time.Now()\n		}\n", CLI, SILENCE),
 ("it asks for ever", JN, "		case err != nil && time.Since(heard) > joinPatience:\n", "		case err != nil && time.Since(heard) > 2*joinPatience:\n", CLI, SILENCE),
 ("settings of a later release are written", JN, "	if _, err := config.ParseBootstrap([]byte(given.File), config.EnvOnly()); err != nil {\n", "	if _, err := config.ParseBootstrap([]byte(given.File), config.EnvOnly()); false && err != nil {\n", CLI, KEPT),
 ("a file goes above the directory", JN, NAMES, "		if name == defaultBootstrapPath {\n", CLI, KEPT),
 ("a file goes in the settings' place", JN, NAMES, NAMES.replace(" || name == defaultBootstrapPath", ""), CLI, KEPT),
 ("a file may have no name", JN, NAMES, NAMES.replace(" || !filepath.IsLocal(name)", ""), CLI, KEPT),
 ("its key goes first", JN, "	plain, err := j.key.Open(j.code.ID(), answer.Sealed)\n", "	_ = os.Remove(filepath.Join(j.dir, joinKeyFile))\n	plain, err := j.key.Open(j.code.ID(), answer.Sealed)\n", CLI, KEPT),
 ("settings that are there aren't looked for", JN, "	switch _, err := os.Lstat(j.settings()); {\n", "	switch _, err := os.Lstat(j.settings() + \".none\"); {\n", CLI, HAS),
 ("an address with a password is taken", JN, " || at.User != nil || at.RawQuery != \"\"", " || at.RawQuery != \"\"", CLI, WRONG),
 ("an address with a query is taken", JN, " || at.User != nil || at.RawQuery != \"\"", " || at.User != nil", CLI, WRONG),
 ("a wrong address is repeated", JN, "\"name, password or query in it\")\n", "\"name, password or query in it: \" + named)\n", CLI, WRONG),
 ("the whole trouble is compared", JN, "		return broke.Op + \" \" + broke.Err.Error()\n", "		return err.Error() + broke.Op\n", CLI, ONCE),
 # the notice
 ("a notice goes by the machine's name", NJ, "Name: s.Join},\n", "Name: s.Name},\n", NO, SAID),
 ("a notice has no characters", NJ, "\"Its own screen shows \" + s.Characters + \". Let it in", "\"Its own screen shows it\" + \". Let it in", NO, SAID),
 ("a title ends in a colon", NJ, "		if s.Name != \"\" {\n", "		if s.Name != \"\" || true {\n", NO, SAID),
 ("who waits isn't among the notices", AR, "redirects, emails, joins, now), listed)\n", "redirects, emails, joins[:0], now), listed)\n", QU, ADMINS),
 ("joins that aren't read are none", AR, "\"advisor_node_joins_unread\", \"error\", err.Error())\n		return nil, false\n", "\"advisor_node_joins_unread\", \"error\", err.Error())\n		return nil, true\n", QU, ADMINS),
 ("an answer without them is whole", AR, " && emailsKnown && joinsKnown\n", " && emailsKnown\n", QU, ADMINS),
 ("a notice has no name", AR, "			servers[i].Name = is.Machine.Name\n", "			servers[i].Name = \"\"\n", QU, ADMINS),
 ("a notice has no instant", AR, "			servers[i].Since = *is.AskedAt\n", "			servers[i].Since = time.Time{}\n", QU, ADMINS),
 ("a join is no change", CH, "		{ChangeOrder, types.NodeJoinActed{}.EventType(), &refused},\n", "", QU, WINDOW),
 # the audit event
 ("the log doesn't say as which node", EV, "			said += \" as \" + e.Node\n", "			said += \"\"\n", TY, SUMM),
 ("one turned away after a yes isn't told from one before", EV, "	case e.Node == \"\":\n		said = \"turned a server away that asked to join\"\n", "	case e.Node != \"a\":\n		said = \"turned a server away that asked to join\"\n", TY, SUMM),
 ("a code taken back is a server turned away", EV, "	case e.Machine == \"\":\n", "	case false && e.Machine == \"\":\n", TY, SUMM),
 ("what was refused reads as done", EV, "	if e.Outcome != AuditApplied {\n", "	if false && e.Outcome != AuditApplied {\n", TY, SUMM),
 ("one that failed isn't marked so", EV, "	e.Failed = e.Outcome.failed()\n", "", TY, FAILED),
 # the settings' round trip, and the rest
 ("a setting isn't in the file", BS, "	Scratch bool `yaml:\"scratch,omitempty\"", "	Scratch bool `yaml:\"-\"", CFP, ROUND),
 ("keys out of Vault aren't said to be", SV, "	s.Keys, s.Vault, s.unwrapped = slices.Clone(keys), nil, true\n", "	s.Keys, s.Vault = slices.Clone(keys), nil\n", CFP, VAULT),
 ("keys still in Vault aren't said to be", BS, "func (s *Secrets) FromVault() bool { return s.Vault != nil || s.unwrapped }\n", "func (s *Secrets) FromVault() bool { return s.unwrapped }\n", CFP, VAULT),
 ("any keys are said to be out of Vault", BS, "func (s *Secrets) FromVault() bool { return s.Vault != nil || s.unwrapped }\n", "func (s *Secrets) FromVault() bool { return s != nil }\n", CFP, VAULT),
 ("nobody sweeps the joins", MT, "		jobs = append(jobs, maintenance.NodeJoinJobs(fleet, e.FleetTime())...)\n", "", EN, "TestTheEngineSweepsEveryShortHorizonTable"),
]
