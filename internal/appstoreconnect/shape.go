package appstoreconnect

// readShape is how a read's request is made, from Apple's document
// (readShapes): whether it pages with limit, the media type its answer comes
// in ("" for JSON), and the query parameters it requires.
type readShape struct {
	limit    bool
	accept   string
	required []string
}
