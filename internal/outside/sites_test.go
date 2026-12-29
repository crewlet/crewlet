package outside_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/outside"
)

// A BROWSER STEP'S SITES ARE THE VENDOR'S OWN HOSTS: the page's host first,
// then each fixed host, at most the limit. Mutation: list the page's own host
// twice, or ignore the limit, and this fails.
func TestABrowserStepsSitesAreTheVendorsOwnHosts(t *testing.T) {
	t.Parallel()
	vendor := outside.Vendor{Hosts: []string{"ads.example.com", "business.example.com", "developers.example.com"}}
	cases := []struct {
		host  string
		limit int
		want  []string
	}{
		{"business.example.com", 5, []string{"business.example.com", "ads.example.com", "developers.example.com"}},
		{"business.example.com", 2, []string{"business.example.com", "ads.example.com"}},
		{"", 5, nil},
	}
	for _, c := range cases {
		if got := vendor.Sites(c.host, c.limit); !slices.Equal(got, c.want) {
			t.Errorf("Sites(%s, %d) = %v, want %v", c.host, c.limit, got, c.want)
		}
	}
}
