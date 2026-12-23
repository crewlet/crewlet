package appstoreconnect

// readShape is how a read's request is made, from Apple's document
// (readShapes): whether it pages with limit, the media type its answer comes
// in ("" for JSON), and the query parameters it requires.
type readShape struct {
	limit    bool
	accept   string
	required []string
}

// Removes is the type of the resources the delete named id lists in its body to
// remove, "" for a delete that takes none and any other operation. The list
// comes from Apple's document (removals), which specgen check holds it to.
func Removes(id string) string { return removals()[id] }
