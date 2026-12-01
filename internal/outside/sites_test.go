package outside_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/outside"
)

// A BROWSER STEP'S SITES ARE THE VENDOR'S OWN HOSTS: the page's host first,
// then each fixed host no parameter picks one of, at most the limit. A
// company's Datadog site is its own, so no other site joins it. Mutation:
// list every fixed host, or ignore the limit, and this fails.
func TestABrowserStepsSitesAreTheVendorsOwnHosts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind, host string
		limit      int
		want       []string
	}{
		{"app_store_connect", "appstoreconnect.apple.com", 5, []string{"appstoreconnect.apple.com"}},
		{"meta_ads", "business.facebook.com", 5,
			[]string{"business.facebook.com", "adsmanager.facebook.com", "developers.facebook.com"}},
		{"meta_ads", "business.facebook.com", 2, []string{"business.facebook.com", "adsmanager.facebook.com"}},
		{"datadog", "app.datadoghq.eu", 5, []string{"app.datadoghq.eu"}},
		{"aws", "us-east-1.console.aws.amazon.com", 5,
			[]string{"us-east-1.console.aws.amazon.com", "console.aws.amazon.com"}},
		{"no_such_vendor", "example.com", 5, nil},
	}
	for _, c := range cases {
		if got := outside.Sites(c.kind, c.host, c.limit); !slices.Equal(got, c.want) {
			t.Errorf("Sites(%s, %s, %d) = %v, want %v", c.kind, c.host, c.limit, got, c.want)
		}
	}
}
