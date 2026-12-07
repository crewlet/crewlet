package artifacts

import "strings"

// THE ARTIFACT'S LINK on the company's own address (ADR-0198): the one address
// the engine hands out for an artifact. Its route on the API listener and every
// reader of a link (the tools, a decision's evidence, a chat preview) spell it
// from here, so a link one of them prints is one the others read.

// LinkPrefix is the path an artifact's link names it under, before its label.
// SINGULAR, because `/artifacts/{id}` is the API's JSON answer for the same id.
const LinkPrefix = "/artifact/"

// Link is id's link under base, a deployment's external address without its
// trailing slash: `<base>/artifact/<label>`. The label rather than the uuid, so
// the link and the artifact's frame host spell the artifact the same way.
func (id ID) Link(base string) string { return base + LinkPrefix + string(id.Label()) }

// ParseRef reads an artifact named by its id or by its label, the two
// spellings the engine prints one in.
func ParseRef(s string) (ID, error) {
	if len(s) == LabelLen {
		return ParseLabel(s)
	}
	return ParseID(s)
}

// LinkedAt is the artifact a URL path names when the path is exactly one
// artifact's link path (LinkPrefix, then its label or id), false for any other.
func LinkedAt(path string) (ID, bool) {
	ref, ok := strings.CutPrefix(path, LinkPrefix)
	if !ok {
		return ID{}, false
	}
	id, err := ParseRef(ref)
	return id, err == nil
}
