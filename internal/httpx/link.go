package httpx

import (
	"net/http"
	"net/url"
	"strings"
)

// NextLink is the target of the `next` relation in a response's RFC 8288
// Link header, nil when the listing has no page after this one.
func NextLink(h http.Header) *url.URL {
	for _, value := range h.Values("Link") {
		for _, link := range strings.Split(value, ",") {
			target, params, _ := strings.Cut(link, ";")
			if !nextRel(params) {
				continue
			}
			u, err := url.Parse(strings.Trim(strings.TrimSpace(target), "<>"))
			if err == nil {
				return u
			}
		}
	}
	return nil
}

// nextRel reports whether a link's parameters name the `next` relation.
func nextRel(params string) bool {
	for _, param := range strings.Split(params, ";") {
		key, value, _ := strings.Cut(strings.TrimSpace(param), "=")
		if strings.EqualFold(key, "rel") && strings.Trim(value, `"`) == "next" {
			return true
		}
	}
	return false
}
