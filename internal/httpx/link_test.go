package httpx_test

import (
	"net/http"
	"testing"

	"github.com/crewlet/crewlet/internal/httpx"
)

func TestNextLinkIsTheNextRelationsTargetAndNothingElse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, link, want string
	}{
		{"github's cursor", `<https://api.github.com/app/hook/deliveries?per_page=100&cursor=v1_9>; rel="next"`,
			"https://api.github.com/app/hook/deliveries?per_page=100&cursor=v1_9"},
		{"next after prev", `<https://h/x?page=1>; rel="prev", <https://h/x?page=3>; rel="next"`, "https://h/x?page=3"},
		{"only first and last", `<https://h/x?page=1>; rel="first", <https://h/x?page=9>; rel="last"`, ""},
		{"a relation that merely contains next", `<https://h/x?page=2>; rel="nextish"`, ""},
		{"no header", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := http.Header{}
			if tc.link != "" {
				h.Set("Link", tc.link)
			}
			got := httpx.NextLink(h)
			switch {
			case tc.want == "" && got != nil:
				t.Fatalf("NextLink = %v, want none", got)
			case tc.want != "" && (got == nil || got.String() != tc.want):
				t.Fatalf("NextLink = %v, want %s", got, tc.want)
			}
		})
	}
}
