# The links between servers are encrypted: the certificates, the two listeners and what dials them, what is counted and logged.
NT, JS, JT = "./internal/nodetls/", "./internal/queue/jetstream/", "./internal/queue/jetstream/jetstreamtest/"
TL, EM, BA, NL, FA = ("internal/nodetls/nodetls.go", "internal/queue/jetstream/embedded.go", "internal/queue/jetstream/brokerauth.go", "internal/queue/jetstream/natslog.go",
                      "internal/queue/jetstream/fleetauth.go")
NAMES, WAY, BAD, ROUTE, LEAF = ("TestAMemberProvesItselfByTheKeyItsCallerNames", "TestNobodyOnTheWayReadsOrAnswersALink", "TestALinkThatIsNotMadeIsAsBadAsWhoseDoingItIs",
    "TestARouteWithoutTheFleetsKeyIsRefused", "TestALeafLinksOnlyWithAKeyItsMemberHolds")
FL, DIAL, SERVE = "./internal/fleetlink/", "internal/fleetlink/dial.go", "internal/fleetlink/serve.go"
BREAKS = [
 # the way in over the dashboard's address
 ("the node doesn't say that its broker has the link", SERVE, "	if _, err = l.Write(hasIt); err != nil {", "	if false {", FL, "TestALinkCarriesWhatTheBrokerAndTheServerSay"),
 ("it says so and has no broker", SERVE, "	broker, err := s.broker(ctx)\n", "	_, _ = l.Write(hasIt)\n	broker, err := s.broker(ctx)\n", FL, "TestADialThatOpensNoLinkSaysWhy"),
 ("nobody waits until the broker has the link", DIAL, "		_, err = io.ReadFull(l, make([]byte, len(hasIt)))\n", "", FL, "TestADialThatOpensNoLinkSaysWhy"),
 ("the broker's first words are waited for", SERVE, "	if _, err = l.Write(hasIt); err != nil {", "	if false {", JS, "TestALeafJoinsOverTheAPIOfAMember"),
 ("a server with the older key is turned away", TL, "	for _, key := range keys.Keys {\n", "	for _, key := range keys.Keys {\n		if key.ID != keys.ActiveID {\n			continue\n		}\n", FL, "TestAServerThatHasOnlyTheOlderKeyIsTaken"),
 # the certificates
 ("the active key's certificate for every caller", TL, "{ return i.own[hello.ServerName], nil }", "{ return i.own[i.name], nil }", NT, NAMES),
 ("a caller names no key", TL, "	c.RootCAs, c.ServerName = i.trust, i.name\n	known := c.GetCertificate", "	c.RootCAs, c.ServerName = i.trust, \"node.crewlet.internal\"\n	known := c.GetCertificate", NT, NAMES),
 ("a caller trusts the machine's authorities", TL, "	c.RootCAs, c.ServerName = i.trust, i.name\n	known := c.GetCertificate", "	c.ServerName = i.name\n	known := c.GetCertificate", NT, NAMES),
 ("nobody is told of a stranger", TL, "if own == nil && strangers != nil {", "if false {", NT, NAMES),
 ("a node is told of as a stranger", TL, "if own == nil && strangers != nil {", "if strangers != nil {", NT, NAMES),
 ("a stranger's tag is left out", TL, "strangers(hello.Conn.RemoteAddr(), tagIn(hello.ServerName))", 'strangers(hello.Conn.RemoteAddr(), "")', NT, NAMES),
 ("any label is a tag", TL, "if !ours || err != nil || len(tag) != len(runtoken.KeyTag(AuthorityDomain, \"\")) {", "if !ours || err != nil {", NT, NAMES),
 ("a tag may be of anything", TL, "if _, err = base64.RawURLEncoding.DecodeString(string(tag)); err != nil {", "if false {", NT, NAMES),
 # the links
 ("the leaf listener has no TLS", EM, "opts.LeafNode.TLSConfig = cfg.FleetAuth.identity.Link(leafProtocol, auth.strangers(ListenerLeaf))", "_ = leafProtocol", JS, WAY),
 ("the leaf listener greets first", EM, "opts.LeafNode.TLSHandshakeFirst = true", "opts.LeafNode.TLSHandshakeFirst = false", JS, WAY),
 ("a leaf dials in clear", EM, "r.TLSConfig, r.TLSHandshakeFirst = cfg.FleetAuth.identity.Link(leafProtocol, nil), true", "_ = r", JS, WAY),
 ("the routes have no TLS", EM, "opts.Cluster.TLSConfig = cfg.FleetAuth.identity.Link(routeProtocol, auth.strangers(ListenerRoute))", "_ = routeProtocol", JS, WAY),
 ("a route that is dialled believes anybody", EM, "opts.Cluster.TLSTimeout = leafHandshakeTerm.Seconds()", "opts.Cluster.TLSTimeout = leafHandshakeTerm.Seconds()\n			opts.Cluster.TLSConfig.InsecureSkipVerify = true", JS, WAY),
 ("a leaf believes anybody", EM, "			r.TLSTimeout = leafHandshakeTerm.Seconds()", "			r.TLSTimeout = leafHandshakeTerm.Seconds()\n			r.TLSConfig.InsecureSkipVerify = true", JS, WAY),
 # what is counted
 ("the route's strangers aren't counted", EM, "cfg.FleetAuth.identity.Link(routeProtocol, auth.strangers(ListenerRoute))", "cfg.FleetAuth.identity.Link(routeProtocol, nil)", JT, ROUTE),
 ("the leaf's strangers aren't counted", EM, "cfg.FleetAuth.identity.Link(leafProtocol, auth.strangers(ListenerLeaf))", "cfg.FleetAuth.identity.Link(leafProtocol, nil)", JS, LEAF),
 ("every leaf is answered as the active key's node", TL, "{ return i.own[hello.ServerName], nil }", "{ return i.own[i.name], nil }", JS, LEAF),
 ("a stranger with a key counts as one without", BA, '		p := PresentedUnknown\n		if tag == "" {\n			p = PresentedNone\n		}', "		p := PresentedNone", JT, ROUTE),
 ("one without a key counts as one with", BA, '		if tag == "" {\n			p = PresentedNone\n		}\n		a.refuse', "		a.refuse", JT, ROUTE),
 ("a certificate turned away isn't counted", NL, 'l.auth.refuse(PeerRefusal{h.listener, PresentedInvalid}, "", h.with)', "_ = h.with", JS, BAD),
 ("nats-server's words are others", NL, '" - TLS %s handshake error: %v%s"', '" - TLS handshake error: %v"', JT, ROUTE),
 ("a route's is the leaf's", NL, 'if v[0] == "route" {', "if false {", JS, BAD),
 # how bad it is
 ("a dialler without a key in common only warns", NL, "level, h.said = slog.LevelError, h.said+\": \"+otherKeys", "h.said += \": \" + otherKeys", JS, BAD),
 ("it doesn't say what to do", NL, 'h.said+": "+otherKeys', "h.said", JS, BAD),
 ("a member without the key is the same as any", NL, ", said == hasNoKey:", ":", JS, BAD),
 ("other material is the same as any", NL, "case errors.As(h.err, &theirs), said == hasNoKey:", "case said == hasNoKey:\n		_ = theirs", JS, BAD),
 ("a stranger's knocking is a warning", NL, "case said == namedNobody, isGone(h.err):", "case isGone(h.err):\n		_ = namedNobody", JS, BAD),
 ("a probe is a warning", NL, "case said == namedNobody, isGone(h.err):", "case said == namedNobody:", JS, BAD),
]
