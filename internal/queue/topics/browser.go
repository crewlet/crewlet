package topics

import "github.com/google/uuid"

// A SEAT'S BROWSER SCREEN, crossing between the node holding the seat and the
// nodes whose people watch it (internal/browser/screen). NOT EVENTS, for
// SearchPrefix's reason: the queue's ephemeral verbs, never a stream, since a
// frame is worth nothing once a newer one is shown. Under no log's prefix, so
// no stream's wildcard captures one, and no metric is named under it, for
// PresencePrefix's reason: a metric sharing the space's head is one the
// hand-built subject guard cannot tell from a subject.
const (
	// BrowserPrefix prefixes every subject of a seat's browser screen.
	BrowserPrefix = "crewlet.browser."
	// BrowserViewPrefix prefixes one node's view subject, followed by the
	// node's id escaped as a token: where a viewer's node asks the node
	// holding a seat for its browser, a watch or a read, signed, and only
	// the node the subject names answers.
	BrowserViewPrefix = BrowserPrefix + "view."
	// BrowserLivePrefix prefixes the broadcast of one job's screen, which
	// the node holding its seat sends while somebody watches it and every
	// node following the job listens to.
	BrowserLivePrefix = BrowserPrefix + "live."
)

// BrowserLive is the broadcast of one job's screen, named by the job's launch,
// "" for [uuid.Nil]: a subject built around no launch is one nobody listens
// on. A [uuid.UUID] rather than a string, for [AgentInbox]'s reason.
func BrowserLive(launch uuid.UUID) string {
	if launch == uuid.Nil {
		return ""
	}
	return BrowserLivePrefix + launch.String()
}
