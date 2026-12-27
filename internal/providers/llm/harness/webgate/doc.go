// Package webgate is the way out of one harness run on the engine host: an HTTP
// proxy of the engine's, on loopback, that carries the run's requests to the
// public internet and to the addresses its entry names, and refuses the rest.
//
// WHY A PROXY. A phase on the engine host keeps its harness's web fetch, and the
// model chooses the address. The engine's own network is reachable from there:
// a service on loopback, one on a private network, and the link-local address a
// cloud hands out credentials on. No setting of these harnesses refuses one, and
// a proxy is what all of them can be pointed at. It judges the address at its
// own connect ([httpx.DialOffHost]), so a name that resolves to a private address
// or to one of this machine's own,
// a resolver that answers twice and a redirect are each judged as what they
// reach. A harness that dials past a proxy cannot be held by one, so which
// harness runs behind it is its profile's to state
// (harnessprofile.HostTools.Fetch) and a daily check's to hold
// (internal/harnesscheck).
//
// WHAT IT CANNOT TELL APART is the harness's own request and its model's fetch:
// both arrive from one process. So an address the entry names (a model gateway,
// a telemetry collector) is reached by a fetch too, and is admitted as narrowly
// as it can be, by its exact host and port ([Config.Addresses]): the same host
// on another port is refused, and so is another name for the same address. A
// cloud's service, which a private network may answer for itself, is admitted by
// the service's own name ([Config.Hosts]), never by the cloud's domain, where a
// load balancer inside that network has a name too.
//
// THE METADATA ADDRESS is the one place the two are told apart. An entry on
// Google's or Azure's cloud signs in with a token it asks that address for, in
// plain HTTP and with a header the cloud requires so that a fetch, which can set
// none, gets nothing. The proxy asks for the same header ([Config.Metadata]) on
// a GET, for an entry of that cloud alone. A tunnel hides a request's headers, so
// none is opened there. AWS's client asks past any proxy and needs no rule. An
// entry that names a metadata address opens nothing by it.
//
// ONE PER LAUNCH: its own port and a credential minted for it, both gone when
// the run ends ([Gate.Close]), its open connections with them. So no other
// program on the host borrows the operator's proxy through it, and no entry's
// gateway is another's. It sets no idle limit: a model may think for longer than
// any that would be worth having, and the run's own deadline ends it.
//
// A CLOSED RUN REACHES ITS ENTRY'S ADDRESSES ALONE ([Config.Closed]): one in a box
// with no network, whose only way out this is, and where the model runs commands of
// its own. A command can say anything, so nothing is taken at its word: no header
// opens the metadata address, a name that is not the entry's is not even looked up,
// and a tunnel's greeting must ask for the host that it was opened to. What stays
// open is the service itself, to whoever's account a command shows there, and what
// its front answers inside a tunnel, which nothing here can read.
//
// THE OPERATOR'S PROXY IS BEHIND IT. The run is told this proxy and an empty
// NO_PROXY, since an entry in one naming loopback would send a fetch there past
// the gate; what the operator set (HTTPS_PROXY, HTTP_PROXY, ALL_PROXY, NO_PROXY)
// is applied here instead. A name sent on to the operator's proxy is resolved by
// it, so what that proxy may reach is its to decide, as it is for every guarded
// client (package httpx); an address written out is still judged here.
//
// NEITHER A FAILURE NOR A REFUSAL IS SILENT. The harness sees a server that is
// down as it would with no proxy between ([Gate.fail]), so the engine's log is
// where an operator reads why an address was not reached ([Config.Failed]).
package webgate
