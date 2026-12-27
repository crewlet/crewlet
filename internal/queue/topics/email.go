package topics

// THE EMAIL LOG: every step of every email the company's agents get and send, what is
// used up of its limits, and the addresses nobody writes to first, ordered on one stream
// and applied into every data node's replicated estate (internal/emaildomain).
//
// A LOG OF ITS OWN rather than records on another domain's: strangers cause its records,
// so a flood of them fills this log and no other, and a record one build cannot decode
// here must never freeze another domain's apply.
const (
	// EmailLogStream is the email domain's ordered stream.
	EmailLogStream = "CREWLET_EMAIL_LOG"

	// EmailLogPrefix prefixes every subject on it. A record's own path, its kind and its
	// id, is appended to this with a dot.
	EmailLogPrefix = "crewlet.email.log"

	// EmailLogWildcard is the subject space the stream is created with.
	EmailLogWildcard = EmailLogPrefix + ".>"
)

// EmailLogSubject is the subject one email record is published on.
func EmailLogSubject(kind, id string) string { return LogSubject(EmailLogPrefix, kind, id) }

// EmailLogPath is [EmailLogSubject]'s inverse.
func EmailLogPath(subject string) (kind, id string, ok bool) {
	return LogPath(EmailLogPrefix, subject)
}
