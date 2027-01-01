"""Piece 8 of #2969, its second part: a node's link to the others over the dashboard's address."""
FLK, DIAL, SERVE, TLS, SOCK = ("internal/fleetlink/fleetlink.go", "internal/fleetlink/dial.go", "internal/fleetlink/serve.go", "internal/nodetls/nodetls.go",
                                    "internal/sockcount/sockcount.go")
TUN, EMB, LOG, CFG = ("internal/queue/jetstream/tunnel.go", "internal/queue/jetstream/embedded.go", "internal/queue/jetstream/natslog.go", "internal/config/bootstrap.go")
AUTH, MOUNT, BOOT, BACK, RUN, MAIN = ("internal/api/auth/auth.go", "internal/api/fleetlink.go", "internal/api/boot.go", "internal/engine/backends.go", "internal/engine/run.go", "cmd/crewlet/main.go")
FP, TP, SP, QP, CP, AP, EP, MP = ("./internal/fleetlink/", "./internal/nodetls/", "./internal/sockcount/", "./internal/queue/jetstream/", "./internal/config/",
                                      "./internal/api/", "./internal/engine/", "./cmd/crewlet/")
CARRIES, OTHERKEYS, STRANGE, SILENT, STRANGERS = ("TestALinkCarriesWhatTheBrokerAndTheServerSay", "TestAServerWithOtherKeysNeverReachesTheBroker", "TestAServerTalksToNoBrokerOfAnotherCompany",
                                                  "TestACallerThatProvesNothingIsLetGo", "TestAStrangerIsTurnedAwayByTheirRequest")
TAKEN, CLOSES, IDLE, LENGTH, NOCOUNT, WHY, SLOW, GONE, H2 = ("TestTheFarEndSaysWhatItsBrokerHasTaken", "TestEitherEndClosesALinkThatTheOtherDoesNotRead", "TestALinkIsNeverIdleForAMinute", "TestAMessageOfAnyLengthIsRead",
                                                         "TestACountThatIsNoneEndsTheLink", "TestADialThatOpensNoLinkSaysWhy", "TestWhatTakesMinutesToCrossArrives", "TestALinkWhoseFarEndTakesNothingEnds", "TestANodeDialsNoAddressWhoseCertificateItDoesNotTrust")
SAME, WITHOUT, ROTATE, CLOCK, ONETHING, ANEW, DERIVES, CANTSIGN = ("TestTwoNodesWithTheSameKeysProveThemselvesToEachOther", "TestANodeWithoutTheKeysProvesNothing", "TestARotationOfTheKeysKeepsEveryNodeProven",
    "TestAWrongClockKeepsNoNodeOut", "TestAConnectionForOneThingIsTakenForNoOther", "TestEachConnectionIsProvenAnew", "TestEveryNodeDerivesTheSameAuthority", "TestAKeyringThatCannotSignIsRefused")
JOINS, LIST, NOPROOF, ALONE, OWN, TOLD, NOMEMBER, TERM = ("TestALeafJoinsOverTheAPIOfAMember", "TestAListNamesMembersByTheirListenerOrTheirAPI", "TestALeafThatCannotProveItselfDialsNoAPI",
    "TestTheListenerForTheAPIIsThisHostsAlone", "TestAMembersOwnListenerTakesWhatComesOverItsAPI", "TestALeafIsToldWhyAnAPITookNoLink", "TestALeafWithNoMemberToReachNamesTheLink", "TestALinksHandshakeIsGivenARequestsTerm")
API, STARTING, NATS = "TestTheAPITakesTheLinkOfAnotherNode", "TestAStartingNodeTakesLinksOnceItsBrokerRuns", "TestAnAPIWithoutABrokerOfItsOwnSaysWhereToGo"
LETSIN, BEFORE = "TestAMemberThatServesTheAPILetsNodesInByIt", "TestTheWayInIsOpenBeforeANodeHasRecovered"
OTHER = 'case errors.As(err, new(x509.UnknownAuthorityError)):'
PASSES, WORDS = 'TestAPassIsTakenFromTheKeysHoldersAlone', 'TestAProxyMayAskForALinkInItsOwnWords'
EACH, NOTAKER = 'TestTheLogNamesEachAPIByItsAddress', 'TestAMemberThatTakesNothingIsGivenUp'
TELLS = '\tc.telling.Go(c.tell)\n'
ADMITS = 'if !s.identity.Admits(r.Header.Get(PassHeader)) {'
ADDS, TAKES_PASS = "\t\tid.trust.AddCert(from.cert)\n", "\t\tid.passes = append(id.passes, pass)\n"
ACTIVE = "\t\tif key.ID != keys.ActiveID {\n\t\t\tcontinue\n\t\t}\n\t\tid.pass = pass\n"
FORGET, KEEP = "\tdelete(t.refused[link], member)\n", "\t\tt.refused[link][member] = err\n"
ONLOOPBACK = '\t\tif cfg.LeafPort == 0 {\n\t\t\topts.LeafNode.Host, opts.LeafNode.Port = "127.0.0.1", AnyPort\n\t\t\topts.LeafNode.NoAdvertise = true\n'
MEMBERAPI = "cfg.LeavesOverAPI = b.BrokerKind() == placement.BrokerMember && b.ServesAPI()"
TAKES = "\tif opts.TakesLinks != nil && backends.FleetLinks() != nil {\n\t\topts.TakesLinks(backends.FleetLinks())\n\t}\n"
BREAKS = [
  ("an end says nothing of what it has passed on", FLK, TELLS, "\tc.telling.Go(func() { <-c.ended })\n", FP, TAKEN + "|" + IDLE),
  ("it says so once", FLK, "\t\ttold, last = passed, time.Now()\n", "\t\ttold, last = passed, time.Now()\n\t\tif told > 0 {\n\t\t\treturn\n\t\t}\n", FP, TAKEN),
  ("where nothing crosses it says so every ninety seconds", FLK, "const tellAtLeast = 25 * time.Second", "const tellAtLeast = 90 * time.Second", FP, IDLE),
  ("where nothing crosses it says nothing", FLK, "if passed == told && time.Since(last) < tellAtLeast {", "if passed == told {", FP, IDLE),
  ("pings keep the link", FLK, TELLS, TELLS + "\tc.telling.Go(func() {\n\t\tfor {\n\t\t\tselect {\n\t\t\tcase <-c.ended:\n\t\t\t\treturn\n\t\t\tcase <-time.After(25 * time.Second):\n\t\t\t}\n"
   "\t\t\tif c.ws.Ping(context.Background()) != nil {\n\t\t\t\treturn\n\t\t\t}\n\t\t}\n\t})\n", FP, SLOW),
  ("a message waits for ever", FLK, "ctx, done := context.WithTimeout(context.Background(), SendTerm)", "ctx, done := context.WithCancel(context.Background())", FP, GONE),
  ("a message has a minute", FLK, "const SendTerm = 4 * time.Minute", "const SendTerm = time.Minute", FP, SLOW),
  ("a count that is none is left out", FLK, '\t\treturn fmt.Errorf("fleetlink: the far end\'s count of what it has passed on: %w", err)\n', "\t\treturn nil\n", FP, NOCOUNT),
  ("another company's node is any failure", DIAL, OTHER, OTHER.replace("case ", "case false && "), FP, STRANGE),
  ("a node that shows another key is any failure", DIAL, OTHER, OTHER.replace("case ", "case false && "), FP, OTHERKEYS + "/none_but_the_one_that_the_node_no_longer_shows"),
  ("the answer of a node with other keys is any answer", DIAL, "if refused.Error == string(httpjson.CodeLinkOtherKeys) {", 'if refused.Error == "" && len(said) == 0 {', FP, OTHERKEYS + "/none_of_the_node's"),
  ("a dial follows wherever it is sent", DIAL, "error { return http.ErrUseLastResponse }", "error { return nil }", FP, WHY),
  ("the node's own words are left out", DIAL, "cmp.Or(refused.Message, strings.TrimSpace(string(said)))", 'cmp.Or("", strings.TrimSpace(string(said)))', FP, WHY),
  ("an answer that isn't JSON is left out", DIAL, "cmp.Or(refused.Message, strings.TrimSpace(string(said)))", "cmp.Or(refused.Message, strings.TrimSpace(string(said[:0])))", FP, WHY),
  ("a proxy speaks for a node", DIAL, "if httpjson.Marked(answer.Header) {", "if httpjson.Marked(answer.Header) || answer.StatusCode != 0 {", FP, WHY),
  ("a page to sign in at is the address that moved", DIAL, "case to != nil && strings.HasSuffix(to.Path, Path):", "case to != nil:", FP, WHY),
  ("a moved address is a page to sign in at", DIAL, "case to != nil && strings.HasSuffix(to.Path, Path):", "case to != nil && strings.HasSuffix(to.Path, Path+Path):", FP, WHY),
  ("the query of where it sends is said", DIAL, 'to.Scheme, to.Host, strings.TrimSuffix(to.Path, Path))', 'to.Scheme, to.Host, strings.TrimSuffix(to.Path, Path)+"?"+to.RawQuery)', FP, WHY),
  ("a proxy's refusal is a wrong address", DIAL, "case to != nil, status == http.StatusUnauthorized, status == http.StatusForbidden:", "case to != nil:", FP, WHY),
  ("a restart behind a proxy is a wrong address", DIAL, "case status == http.StatusBadGateway, status == http.StatusServiceUnavailable, status == http.StatusGatewayTimeout:", "case status < 0:", FP, WHY),
  ("the request shows no pass", DIAL, "http.Header{PassHeader: {d.Identity.Pass()}}", 'http.Header{PassHeader: {d.Identity.Pass()[:0]}}', FP, CARRIES),
  ("a stranger is given a WebSocket", SERVE, ADMITS, ADMITS.replace("if ", "if false && "), FP, STRANGERS),
  ("a plain request is asked for a WebSocket before its pass", SERVE, ADMITS, 'if names(r.Header, "Upgrade", "websocket") && !s.identity.Admits(r.Header.Get(PassHeader)) {', AP, API),
  ("a request that lost its upgrade gets the library's words", SERVE, 'if !names(r.Header, "Connection", "upgrade") || !names(r.Header, "Upgrade", "websocket") {', 'if names(r.Header, "", "") {', FP, WHY),
  ("a header's list is one word", SERVE, 'strings.Split(list, ",")', "strings.Fields(list)", FP, WORDS),
  ("a header's word is in lower case", SERVE, "return strings.EqualFold(strings.TrimSpace(one), word)", "return strings.TrimSpace(one) == word", FP, WORDS),
  ("what it has read counts as passed on", FLK, "\t\tc.got += uint64(n)\n", "\t\tc.got += uint64(n)\n\t\tc.passed.Store(c.got)\n", FP, TAKEN),
  ("a long message ends the link", FLK, "ws.SetReadLimit(-1)", "ws.SetReadLimit(32 << 10)", FP, LENGTH),
  ("a close waits for the other's goodbye", FLK, "err := c.ws.CloseNow()", 'err := c.ws.Close(websocket.StatusNormalClosure, "")', FP, CLOSES),
  ("the broker's first words are lost", DIAL, "l.first = first[:n]", "l.first = first[n:n]", FP, CARRIES),
  ("a dial waits for no word of the broker", DIAL, "\tif err == nil {\n\t\tfirst := make([]byte, 4<<10)\n", "\tif err == nil && false {\n\t\tfirst := make([]byte, 4<<10)\n", FP, OTHERKEYS + "/a_newer_one_that_the_node_has_not"),
  ("a dial has no end", DIAL, "ctx, done := context.WithTimeout(ctx, DialTerm)", "ctx, done := context.WithCancel(ctx)", FP, WHY),
  ("whoever holds the address is dialled", DIAL, "\t\tt.DialContext = (&net.Dialer{Timeout: dialStep}).DialContext\n",
   "\t\tt.DialContext = (&net.Dialer{Timeout: dialStep}).DialContext\n\t\tt.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}\n", FP, H2),
  ("a broker that says nothing is waited for without end", DIAL, "\tdefer context.AfterFunc(ctx, func() { _ = l.raw.Close() })()\n", "", FP, WHY),
  ("a member without keys takes leaves over its API", EMB, "\t\ttakesLeaves || len(cfg.LeafURLs) > 0) {", "\t\tcfg.LeafPort != 0 || len(cfg.LeafURLs) > 0) {", QP, "TestAFleetListenerWithNoKeysIsRefused"),
  ("a stranger has a minute", SERVE, "const proveWithin = 2 * jsapi.RequestTerm", "const proveWithin = 12 * jsapi.RequestTerm", FP, SILENT),
  ("the broker is asked before the proof", SERVE, "\tif err = s.prove(r.Context(), l); err != nil {\n", "\tif early, err := s.broker(r.Context()); err == nil {\n\t\t_ = early.Close()\n\t}\n\tif err = s.prove(r.Context(), l); err != nil {\n", FP, SILENT),
  ("one end's close leaves the other open", SERVE, "\t\t_ = to.Close()\n", "", FP, CARRIES),

  ("a dialler without a certificate is taken", TLS, "tls.RequireAndVerifyClientCert", "tls.VerifyClientCertIfGiven", TP, WITHOUT + "/a_dialler_that_has_none"),
  ("any certificate will do", TLS, "tls.RequireAndVerifyClientCert", "tls.RequireAnyClientCert", TP, WITHOUT + "/a_stranger_that_dials"),
  ("whoever answers is taken", TLS, "\tc.RootCAs, c.ServerName = i.trust, serverName\n", "\tc.RootCAs, c.ServerName, c.InsecureSkipVerify = i.trust, serverName, true\n", TP, WITHOUT + "/a_stranger_that_answers"),
  ("the active key's authority alone is trusted", TLS, (ADDS, ACTIVE), ("", ACTIVE + ADDS), TP, ROTATE),
  ("the last key signs", TLS, ACTIVE, ACTIVE.replace("key.ID != keys.ActiveID", 'key.ID == ""'), TP, ROTATE),
  ("the active key's pass alone is taken", TLS, (TAKES_PASS, ACTIVE), ("", ACTIVE + TAKES_PASS), TP, PASSES),
  ("the pass shown is the last key's", TLS, ACTIVE, "\t\tid.pass = pass\n" + ACTIVE.replace("\t\tid.pass = pass\n", ""), TP, PASSES),
  ("any pass is taken", TLS, "return admits == 1", "return admits >= 0", TP, PASSES),
  ("a pass says nothing of the key's name", TLS, "runtoken.DeriveKey(PassDomain, key.ID, key.Material)", 'runtoken.DeriveKey(PassDomain, "", key.Material)', TP, PASSES),
  ("a pass says nothing of the key's material", TLS, "runtoken.DeriveKey(PassDomain, key.ID, key.Material)", "runtoken.DeriveKey(PassDomain, key.ID, key.ID)", TP, PASSES),
  ("a certificate runs out in a year", TLS, "forever = time.Date(9999, time.December, 31, 23, 59, 59, 0, time.UTC)", "forever = time.Now().AddDate(1, 0, 0)", TP, CLOCK),
  ("it is good from its making on", TLS, "always  = time.Unix(0, 0).UTC()", "always  = time.Now()", TP, CLOCK),
  ("a connection is for whatever it is used for", TLS, "if s.NegotiatedProtocol != protocol {", "if false && s.NegotiatedProtocol != protocol {", TP, ONETHING),
  ("a ticket is as good as a proof", TLS, "c.SessionTicketsDisabled = true", "c.SessionTicketsDisabled = false", TP, ANEW),
  ("a node signs for others", TLS, "KeyUsage:    x509.KeyUsageDigitalSignature,", "KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,", TP, DERIVES),
  ("each node makes an authority up", TLS, "runtoken.DeriveKey(AuthorityDomain, key.ID, key.Material)", "[]byte(rand.Text() + rand.Text())[:ed25519.SeedSize]", TP, SAME + "|" + DERIVES),
  ("keys that can't sign are taken", TLS, "if !keys.Usable() {", "if false && !keys.Usable() {", TP, CANTSIGN),

  ("the socket is asked first", SOCK, "\tfor layer := range layers(c) {\n\t\tif told", "\tvar first uint64\n\tif control(c, func(fd uintptr) (err error) { first, err = socketAcked(fd, written); return err }) == nil {\n\t\treturn first, nil\n\t}\n"
    "\tfor layer := range layers(c) {\n\t\tif told", SP, "TestWhatTheFarEndSaysItHasTakenIsTheCount"),
  ("the outermost layer alone is asked", SOCK, "\t\t\treturn told.Taken(), nil\n\t\t}\n", "\t\t\treturn told.Taken(), nil\n\t\t}\n\t\tbreak\n", SP, "TestWhatTheFarEndSaysItHasTakenIsTheCount"),

  ("the lease link is metered too", TUN, "\tif link == dataLink {\n", '\tif link != "" {\n', QP, JOINS),
  ("the lease link dials past the tunnel", TUN, "\tfor _, r := range remotes {\n\t\tr.Proxy.URL", "\tfor _, r := range remotes {\n\t\tif linkIn(r.LocalAccount) != dataLink {\n\t\t\tcontinue\n\t\t}\n\t\tr.Proxy.URL", QP, TERM),
  ("why no member was found isn't kept", TUN, KEEP, "", QP, TOLD + "|" + NOMEMBER),
  ("it is kept past a dial that found one", TUN, FORGET, "", QP, TOLD),
  ("both links have one reason", TUN, KEEP, "\t\tt.refused[dataLink][member], t.refused[leaseLink][member] = err, err\n", QP, TOLD),
  ("the one asked last alone has its reason", TUN, FORGET, "\tclear(t.refused[link])\n", QP, TOLD),
  ("a write to a member waits for ever", TUN, "\t\t\t_ = dst.SetWriteDeadline(time.Now().Add(fleetlink.SendTerm))\n", "", QP, NOTAKER),
  ("a node with no certificate dials an API", TUN, "if len(t.apis) > 0 && cfg.Identity == nil {", "if false && len(t.apis) > 0 && cfg.Identity == nil {", QP, NOPROOF),
  ("one that needs none is refused", TUN, "if len(t.apis) > 0 && cfg.Identity == nil {", "if cfg.Identity == nil {", QP, NOPROOF),
  ("the listener for the API is on every interface", EMB, ONLOOPBACK, ONLOOPBACK.replace("127.0.0.1", "0.0.0.0"), QP, ALONE),
  ("it is told to the leaves", EMB, ONLOOPBACK, ONLOOPBACK.replace("NoAdvertise = true", "NoAdvertise = false"), QP, ALONE),
  ("it stands in place of the file's", EMB, ONLOOPBACK, ONLOOPBACK.replace("cfg.LeafPort == 0", "cfg.LeavesOverAPI"), QP, ALONE),
  ("a member that keeps nothing takes links", EMB, 'if takesLeaves && cfg.StoreDir == "" {', 'if cfg.LeafPort != 0 && cfg.StoreDir == "" {', QP, ALONE),
  ("a leaf takes links", EMB, "case cfg.LeafPort != 0 || cfg.LeavesOverAPI:", "case cfg.LeafPort != 0:", QP, ALONE),
  ("two APIs have one stand-in", EMB, "strconv.Itoa(i+1)", "strconv.Itoa(min(i, 0)+1)", QP, LIST),
  ("a leaf of an API goes on to other listeners", EMB, 'r.IgnoreDiscoveredServers || m.api != ""', 'r.IgnoreDiscoveredServers && m.api != ""', QP, LIST),
  ("a leaf of a listener goes on to none", EMB, 'r.IgnoreDiscoveredServers || m.api != ""', "r.IgnoreDiscoveredServers || m.dial != nil", QP, LIST),
  ("127.0.0.1 is dialled whatever the file names", EMB, 'DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))', 'DialContext(ctx, "tcp", net.JoinHostPort(host[:0]+"127.0.0.1", strconv.Itoa(port)))', QP, OWN),
  ("a broker with no leaf listener is dialled", EMB, '\tif port == 0 {\n\t\treturn nil, errors.New("jetstream: this node has no broker', '\tif port < 0 {\n\t\treturn nil, errors.New("jetstream: this node has no broker', QP, OWN),
  ("a start that found no member doesn't say why", EMB, 'said = ". When last asked: " + said', "said = said[:0]", QP, NOMEMBER),
  ("the log names an API only where it quotes it", LOG, "names = append(names, m.dial.Host, m.api)", 'names = append(names, fmt.Sprintf("%q", m.dial.Host), fmt.Sprintf("%q", m.api))', QP, EACH),
  ("the log takes the twelfth for the first", LOG, "range slices.Backward(members)", "range slices.All(members)", QP, EACH),
  ("the log names what stands for the API", LOG, "l.names.Replace(fmt.Sprintf(format, v...))", "fmt.Sprintf(format, v...)", QP, LIST),

  ("a dashboard's address is no member's", CFG, 'case err == nil && (u.Scheme == "https" || u.Scheme == "http"):', 'case false && (u.Scheme == "https" || u.Scheme == "http"):', CP, "TestALeafNamesItsMembersByTheirDashboardOrTheirListener"),
  ("a page of it will do", CFG, 'p.wrap(checkExternalURL(entry, raw, "a member is reached by either",\n\t\t\t\t\t"that a member\'s dashboard is opened at"))', "_ = entry", CP, "TestRolesThatContradictTheNodeAreRefused"),

  ("a link needs a sign-in", AUTH, "\tfleetlink.Path: {},\n", '\tfleetlink.Path + "/x": {},\n', AP, API),
  ("an external NATS isn't said", MOUNT, "httpjson.Fail(w, http.StatusConflict, httpjson.CodeLinkNotTaken)", "http.NotFound(w, r)", AP, NATS),
  ("a starting node takes no link", BOOT, "if links == nil || b.stopping.Load() {", "if links == nil || b.node != b.node[:0] {", AP, STARTING),
  ("one that stops takes them still", BOOT, "if links == nil || b.stopping.Load() {", "if links == nil {", AP, STARTING),

  ("every member lets nodes in by an API", BACK, MEMBERAPI, "cfg.LeavesOverAPI = b.BrokerKind() == placement.BrokerMember", EP, LETSIN),
  ("no member does", BACK, MEMBERAPI, "cfg.LeavesOverAPI = false && b.ServesAPI()", EP, LETSIN),
  ("a command opens the way in too", BACK, "\t\tIdentity:      identity,\n", "\t\tIdentity:      identity,\n\t\tLeavesOverAPI: b.ServesAPI(),\n", EP, LETSIN),
  ("a node has no certificate", BACK, "\t\tIdentity:      identity,\n", "\t\tIdentity:      map[bool]*nodetls.Identity{false: identity}[true],\n", EP, LETSIN),
  ("the way in opens once the node has recovered", RUN, TAKES, TAKES.replace("\t\topts.TakesLinks(", "\t\tdefer opts.TakesLinks("), EP, BEFORE + "/a_member_that_serves_the_API"),
  ("the way in isn't said", RUN, TAKES, TAKES.replace("if opts", "if false && opts"), EP, BEFORE + "/a_member_that_serves_the_API"),
  ("a node that takes no link says it does", RUN, TAKES, TAKES.replace(" && backends.FleetLinks() != nil", ""), EP, BEFORE + "/one_that_serves_none"),

  ("a start hands no link over", MAIN, "opts.TakesLinks = listeners.takesLinks", "_ = listeners.takesLinks", MP, "TestAStartingNodeAnswersItsProbesBeforeItServes"),
  ("the API isn't given what takes links", MAIN, ("\t\tFleetLinks:    e.Backends().FleetLinks(),\n", "\nfunc serveAPI("), ("", "\nvar _ = 0\n\nfunc serveAPI("), MP, "TestEveryNilMeansTrustOptionIsWiredAtTheOneAPICall"),
]
