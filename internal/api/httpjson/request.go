package httpjson

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Flag reads a boolean query parameter: exactly `true` or `false`, given once,
// or absent for false. Anything else (`1`, `yes`, an empty value, the parameter
// twice) is refused naming the parameter, with hint, because the two readings of
// a guess do different things: a check misread as a write writes. ok is false
// once the request is answered.
func Flag(w http.ResponseWriter, r *http.Request, name, hint string) (set, ok bool) {
	values, present := r.URL.Query()[name]
	if !present {
		return false, true
	}
	if len(values) == 1 {
		switch values[0] {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	FailWithFields(w, http.StatusBadRequest, CodeInvalidQuery, Detail{
		"detail": name + " must be true or false, given once",
		"hint":   hint,
	})
	return false, false
}

// IfMatch reads the version If-Match carries, as an ETag of ours does (`"7"`), for a
// write that asks for one: `428` where none was sent and `400` for what is no version,
// both [CodeBadIfMatch] with detail, which says what version the write goes by. `*` is
// none, nor is `"0"`, which a writer takes for no version at all, nor a number past an
// int, as which a tool reads it. ok is false once the request is answered.
func IfMatch(w http.ResponseWriter, r *http.Request, detail string) (version uint64, ok bool) {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	version, err := strconv.ParseUint(strings.Trim(raw, `"`), 10, strconv.IntSize-1)
	if err == nil && version > 0 {
		return version, true
	}
	status := http.StatusBadRequest
	if raw == "" {
		status = http.StatusPreconditionRequired
	}
	FailWithFields(w, status, CodeBadIfMatch, Detail{"detail": detail})
	return 0, false
}

// MergePatchType is the registered type of a JSON merge patch (RFC 7396), and
// the Accept-Patch value (RFC 5789 §3.1) of a resource that takes one.
const MergePatchType = "application/merge-patch+json"

// patchTypes are the types a merge patch may be sent as.
//
// Plain application/json and an absent type are accepted too: published examples
// send one of those.
//
// A different patch format is refused, application/json-patch+json above all:
// its document is a LIST of operations, and a merge patch that is not an
// object replaces the target outright, so the error must say the format was
// wrong, not the shape.
var patchTypes = []string{MergePatchType, "application/json"}

// SendsMergePatch refuses a patch document that is declared as anything but a
// merge patch, with hint, and reports whether the request may go on.
func SendsMergePatch(w http.ResponseWriter, r *http.Request, hint string) bool {
	header := r.Header.Get("Content-Type")
	if header == "" {
		return true
	}
	media := strings.TrimSpace(strings.Split(header, ";")[0])
	if media == "" || slices.Contains(patchTypes, strings.ToLower(media)) {
		return true
	}
	// 415 WITH Accept-Patch, which is the pair RFC 5789 §2.2 names: the
	// refusal has to say what would have worked.
	w.Header().Set("Accept-Patch", MergePatchType)
	FailWithFields(w, http.StatusUnsupportedMediaType, CodeUnsupportedPatchMediaType, Detail{
		"accept_patch": MergePatchType,
		"you_sent":     media,
		"hint":         hint,
	})
	return false
}
