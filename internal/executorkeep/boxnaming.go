package executorkeep

// BoxNaming is what the executor log says of one name of a sealed box, sent and not
// answered (executordomain's Reader.BoxNaming).
type BoxNaming string

const (
	// BoxNamingNamed: the turn's row names the object.
	BoxNamingNamed BoxNaming = "named"
	// BoxNamingPassed: the name landed, and its row is gone since: the box was restored
	// elsewhere, or released.
	BoxNamingPassed BoxNaming = "passed"
	// BoxNamingMoot: it did not land and never can: the turn keeps no session of the
	// conversation, or its row names another object.
	BoxNamingMoot BoxNaming = "moot"
	// BoxNamingOpen: it is not on the log, and may still land while its object may be
	// named (objstore.RecordWithin).
	BoxNamingOpen BoxNaming = "open"
	// BoxNamingUnknown: the ledger can no longer say.
	BoxNamingUnknown BoxNaming = "unknown"
)

// Valid reports whether b is one of them.
func (b BoxNaming) Valid() bool {
	switch b {
	case BoxNamingNamed, BoxNamingPassed, BoxNamingMoot, BoxNamingOpen, BoxNamingUnknown:
		return true
	}
	return false
}
