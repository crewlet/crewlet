package personpush

import (
	"net/url"
	"strings"
)

// The dashboard's addresses an item opens at. A test of the dashboard's holds
// every one of them to a screen (dashboard/src/app/links.test.ts).
const (
	askAddress       = "#/inbox/ask/{id}"
	runAddress       = "#/inbox/run/{turn_id}"
	seatAddress      = "#/inbox/seat/{handle}"
	noticeAddress    = "#/inbox/notice/{id}"
	changeAddress    = "#/inbox/change/{id}"
	artifactAddress  = "#/inbox/artifact/{id}"
	conditionAddress = "#/inbox/condition/{id}"
	roomAddress      = "#/chatlet/{id}"

	// toolServersAddress is where a tool server's own alarm is dealt with: the
	// Inbox lists the server rather than its alarm.
	toolServersAddress = "#/settings/mcp-tools"
)

// addressOf is pattern with id in place of its placeholder, which ends it. AN
// ID'S OWN SLASHES STAY SLASHES: the dashboard joins the segments back.
func addressOf(pattern, id string) string {
	segments := strings.Split(id, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	head, _, _ := strings.Cut(pattern, "{")
	return head + strings.Join(segments, "/")
}
