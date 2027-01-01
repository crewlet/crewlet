"""Piece 8 of #2969, its second part: a node's link to the others over the dashboard's address."""
FLK, DIAL, SERVE, TLS, UNP, SOCK = ("internal/fleetlink/fleetlink.go", "internal/fleetlink/dial.go", "internal/fleetlink/serve.go", "internal/nodetls/nodetls.go",
                                    "internal/unproven/unproven.go", "internal/sockcount/sockcount.go")
TUN, EMB, LOG, CFG = ("internal/queue/jetstream/tunnel.go", "internal/queue/jetstream/embedded.go", "internal/queue/jetstream/natslog.go", "internal/config/bootstrap.go")
AUTH, MOUNT, BOOT, BACK, RUN, MAIN = ("internal/api/auth/auth.go", "internal/api/fleetlink.go", "internal/api/boot.go", "internal/engine/backends.go", "internal/engine/run.go", "cmd/crewlet/main.go")
FP, TP, UP, SP, QP, CP, AP, EP, MP = ("./internal/fleetlink/", "./internal/nodetls/", "./internal/unproven/", "./internal/sockcount/", "./internal/queue/jetstream/", "./internal/config/",
                                      "./internal/api/", "./internal/engine/", "./cmd/crewlet/")
CARRIES, OTHERKEYS, STRANGE, SILENT, STRANGERS = ("TestALinkCarriesWhatTheBrokerAndTheServerSay", "TestAServerWithOtherKeysNeverReachesTheBroker", "TestAServerTalksToNoBrokerOfAnotherCompany",
                                                  "TestACallerThatProvesNothingIsLetGo", "TestCallersThatProveNothingKeepNoServerOut")
TAKEN, CLOSES, IDLE, LENGTH, NOCOUNT, WHY, ORIGIN, H2 = ("TestTheFarEndSaysWhatItsBrokerHasTaken", "TestEitherEndClosesALinkThatTheOtherDoesNotRead", "TestALinkIsNeverIdleForAMinute", "TestAMessageOfAnyLengthIsRead",
                                                         "TestACountThatIsNoneEndsTheLink", "TestADialThatOpensNoLinkSaysWhy", "TestAPageOfAnotherOriginOpensNoLink", "TestANodeDialsAnAddressThatSpeaksHTTP2")
SAME, WITHOUT, ROTATE, CLOCK, ONETHING, ANEW, DERIVES, CANTSIGN = ("TestTwoNodesWithTheSameKeysProveThemselvesToEachOther", "TestANodeWithoutTheKeysProvesNothing", "TestARotationOfTheKeysKeepsEveryNodeProven",
    "TestAWrongClockKeepsNoNodeOut", "TestAConnectionForOneThingIsTakenForNoOther", "TestEachConnectionIsProvenAnew", "TestEveryNodeDerivesTheSameAuthority", "TestAKeyringThatCannotSignIsRefused")
JOINS, LIST, NOPROOF, ALONE, OWN, TOLD, NOMEMBER, TERM = ("TestALeafJoinsOverTheAPIOfAMember", "TestAListNamesMembersByTheirListenerOrTheirAPI", "TestALeafThatCannotProveItselfDialsNoAPI",
    "TestTheListenerForTheAPIIsThisHostsAlone", "TestAMembersOwnListenerTakesWhatComesOverItsAPI", "TestALeafIsToldWhyAnAPITookNoLink", "TestALeafWithNoMemberToReachNamesTheLink", "TestALinksHandshakeIsGivenARequestsTerm")
API, STARTING, NATS = "TestTheAPITakesTheLinkOfAnotherNode", "TestAStartingNodeTakesLinksOnceItsBrokerRuns", "TestAnAPIWithoutABrokerOfItsOwnSaysWhereToGo"
LETSIN, BEFORE = "TestAMemberThatServesTheAPILetsNodesInByIt", "TestTheWayInIsOpenBeforeANodeHasRecovered"
OTHER = 'errors.As(err, &other) && errors.As(err, new(x509.UnknownAuthorityError)),'
REMOTE = 'errors.As(err, &told) && told.Op == "remote error":'
TRUST = "\t\tid.trust.AddCert(from.cert)\n\t\tif key.ID != keys.ActiveID {\n\t\t\tcontinue\n\t\t}\n"
REFUSED = "\tt.refused[link] = err\n"
ONLOOPBACK = '\t\tif cfg.LeafPort == 0 {\n\t\t\topts.LeafNode.Host, opts.LeafNode.Port = "127.0.0.1", AnyPort\n\t\t\topts.LeafNode.NoAdvertise = true\n'
MEMBERAPI = "cfg.LeavesOverAPI = b.BrokerKind() == placement.BrokerMember && b.ServesAPI()"
TAKES = "\tif opts.TakesLinks != nil && backends.FleetLinks() != nil {\n\t\topts.TakesLinks(backends.FleetLinks())\n\t}\n"
BREAKS = [
  ("the far end says nothing of what it took", SERVE, "newConn(ws, client, (*conn).tell)", "newConn(ws, client, func(c *conn) { <-c.ended })", FP, TAKEN),
  ("it says so once", FLK, "\t\ttold = passed\n", "\t\ttold = passed\n\t\tif told > 0 {\n\t\t\treturn\n\t\t}\n", FP, TAKEN),
  ("what it has read counts as passed on", FLK, "\t\tc.got += uint64(n)\n", "\t\tc.got += uint64(n)\n\t\tc.passed.Store(c.got)\n", FP, TAKEN),
  ("a count that is none is left out", FLK, '\t\treturn fmt.Errorf("fleetlink: the far end\'s count of what it has taken: %w", err)\n', "\t\treturn nil\n", FP, NOCOUNT),
  ("a long message ends the link", FLK, "ws.SetReadLimit(-1)", "ws.SetReadLimit(32 << 10)", FP, LENGTH),
  ("a close waits for the other's goodbye", FLK, "err := c.ws.CloseNow()", 'err := c.ws.Close(websocket.StatusNormalClosure, "")', FP, CLOSES),
  ("a ping every ninety seconds", FLK, "const pingEvery = 25 * time.Second", "const pingEvery = 90 * time.Second", FP, IDLE),
  ("no ping", DIAL, "newConn(ws, address, (*conn).ping)", "newConn(ws, address, func(c *conn) { <-c.ended })", FP, IDLE),
  ("the broker's first words are lost", DIAL, "l.first = first[:n]", "l.first = first[n:n]", FP, CARRIES),
  ("a dial waits for no word of the broker", DIAL, "\tif err == nil {\n\t\tfirst := make([]byte, 4<<10)\n", "\tif err == nil && false {\n\t\tfirst := make([]byte, 4<<10)\n", FP, OTHERKEYS + "/a_newer_one_that_the_node_has_not"),
  ("another company's node is any failure", DIAL, OTHER, "false && " + OTHER, FP, STRANGE),
  ("a refusal that comes back is any failure", DIAL, REMOTE, "false && " + REMOTE, FP, OTHERKEYS + "/a_newer_one_that_the_node_has_not"),
  ("a dial follows wherever it is sent", DIAL, "\tclient.CheckRedirect = func(", "\t_ = func(", FP, WHY),
  ("the node's own words are left out", DIAL, 'refused.Message != "" {', 'len(refused.Message) < 0 {', FP, WHY),
  ("a dial has no end", DIAL, "ctx, done := context.WithTimeout(ctx, DialTerm)", "ctx, done := context.WithCancel(ctx)", FP, WHY),
  ("a dial speaks HTTP/2", DIAL, "httpx.Customized(0, httpx.HTTP1, func(", "httpx.Customized(0, func(", FP, H2),
  ("strangers hold every place", SERVE, "unproven.New(mostUnproven)", "unproven.New(1 << 20)", FP, STRANGERS),
  ("a server that has proven itself keeps a stranger's place", SERVE, "\tdefer s.unproven.Leave(l)\n", "", FP, STRANGERS),
  ("a stranger has a minute", SERVE, "const proveWithin = 2 * jsapi.RequestTerm", "const proveWithin = 12 * jsapi.RequestTerm", FP, SILENT),
  ("the broker is asked before the proof", SERVE, "\tif err = s.prove(r.Context(), l); err != nil {\n", "\tif early, err := s.broker(r.Context()); err == nil {\n\t\t_ = early.Close()\n\t}\n\tif err = s.prove(r.Context(), l); err != nil {\n", FP, SILENT),
  ("one end's close leaves the other open", SERVE, "\t\t_ = to.Close()\n", "", FP, CARRIES),
  ("a page of another origin is taken", SERVE, "websocket.Accept(w, r, nil)", "websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})", FP, ORIGIN),

  ("a dialler without a certificate is taken", TLS, "tls.RequireAndVerifyClientCert", "tls.VerifyClientCertIfGiven", TP, WITHOUT + "/a_dialler_that_has_none"),
  ("any certificate will do", TLS, "tls.RequireAndVerifyClientCert", "tls.RequireAnyClientCert", TP, WITHOUT + "/a_stranger_that_dials"),
  ("whoever answers is taken", TLS, "\tc.RootCAs, c.ServerName = i.trust, serverName\n", "\tc.RootCAs, c.ServerName, c.InsecureSkipVerify = i.trust, serverName, true\n", TP, WITHOUT + "/a_stranger_that_answers"),
  ("the active key's authority alone is trusted", TLS, TRUST, TRUST.replace("\t\tid.trust.AddCert(from.cert)\n", "") + "\t\tid.trust.AddCert(from.cert)\n", TP, ROTATE),
  ("the last key signs", TLS, TRUST, TRUST.replace("key.ID != keys.ActiveID", 'key.ID == ""'), TP, ROTATE),
  ("a certificate runs out in a year", TLS, "forever = time.Date(9999, time.December, 31, 23, 59, 59, 0, time.UTC)", "forever = time.Now().AddDate(1, 0, 0)", TP, CLOCK),
  ("it is good from its making on", TLS, "always  = time.Unix(0, 0).UTC()", "always  = time.Now()", TP, CLOCK),
  ("a connection is for whatever it is used for", TLS, "if s.NegotiatedProtocol != protocol {", "if false && s.NegotiatedProtocol != protocol {", TP, ONETHING),
  ("a ticket is as good as a proof", TLS, "c.SessionTicketsDisabled = true", "c.SessionTicketsDisabled = false", TP, ANEW),
  ("a node signs for others", TLS, "KeyUsage:    x509.KeyUsageDigitalSignature,", "KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,", TP, DERIVES),
  ("each node makes an authority up", TLS, "runtoken.DeriveKey(AuthorityDomain, key.ID, key.Material)", "[]byte(rand.Text() + rand.Text())[:ed25519.SeedSize]", TP, SAME + "|" + DERIVES),
  ("keys that can't sign are taken", TLS, "if !keys.Usable() {", "if false && !keys.Usable() {", TP, CANTSIGN),

  ("the newest is closed", UNP, "oldest, u.held = u.held[0], u.held[1:]", "oldest, u.held = u.held[len(u.held)-1], u.held[:len(u.held)-1]", UP, "TestTheNextOneTakesTheOldestsPlace"),
  ("one that has proven itself keeps its place", UNP, "u.held = slices.Delete(u.held, i, i+1)", "_ = slices.Clone(u.held[i:])", UP, "TestOneThatHasProvenItselfIsNeverClosed"),
  ("the socket is asked first", SOCK, "\tfor layer := range layers(c) {\n\t\tif told", "\tvar first uint64\n\tif control(c, func(fd uintptr) (err error) { first, err = socketAcked(fd, written); return err }) == nil {\n\t\treturn first, nil\n\t}\n"
    "\tfor layer := range layers(c) {\n\t\tif told", SP, "TestWhatTheFarEndSaysItHasTakenIsTheCount"),
  ("the outermost layer alone is asked", SOCK, "\t\t\treturn told.Taken(), nil\n\t\t}\n", "\t\t\treturn told.Taken(), nil\n\t\t}\n\t\tbreak\n", SP, "TestWhatTheFarEndSaysItHasTakenIsTheCount"),

  ("the lease link is metered too", TUN, "\tif link == dataLink {\n", '\tif link != "" {\n', QP, JOINS),
  ("the lease link dials past the tunnel", TUN, "\tfor _, r := range remotes {\n\t\tr.Proxy.URL", "\tfor _, r := range remotes {\n\t\tif linkIn(r.LocalAccount) != dataLink {\n\t\t\tcontinue\n\t\t}\n\t\tr.Proxy.URL", QP, TERM),
  ("why no member was found isn't kept", TUN, REFUSED, "\tt.refused[link] = nil\n", QP, TOLD + "|" + NOMEMBER),
  ("it is kept past a dial that found one", TUN, REFUSED, "\tif err != nil {\n\t\tt.refused[link] = err\n\t}\n", QP, TOLD),
  ("both links have one reason", TUN, REFUSED, "\tt.refused[dataLink], t.refused[leaseLink] = err, err\n", QP, TOLD),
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
  ("a broker with no leaf listener is dialled", EMB, '\tif port == 0 {\n\t\treturn nil, errors.New("jetstream: this node has no broker', '\tif port == 0 {\n\t\tfar, _ := net.Pipe()\n\t\treturn far, errors.ErrUnsupported\n\t}\n\tif port < 0 {\n\t\treturn nil, errors.New("jetstream: this node has no broker', QP, OWN),
  ("a start that found no member doesn't say why", EMB, 'last = ". The last that it asked: " + err.Error()', 'last = err.Error()[:0]', QP, NOMEMBER),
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
