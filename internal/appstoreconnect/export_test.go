package appstoreconnect

// ReadShape is read id's request shape from Apple's document: whether it pages
// with limit, its answer's media type ("" for JSON) and its required parameters.
func ReadShape(id string) (limit bool, accept string, required []string) {
	s := readShapes()[id]
	return s.limit, s.accept, s.required
}
