package config

import (
	"regexp"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/coord"
)

// GoogleOAuthClient is a company's own Google OAuth client, from a Google
// Cloud project it controls, that a person's sign-in with Google is made as.
type GoogleOAuthClient struct {
	ClientID     string `yaml:"client_id" json:"client_id" desc:"The OAuth client's ID: <project number>-<id>.apps.googleusercontent.com."`
	ClientSecret string `secret:"true" yaml:"client_secret" json:"client_secret" desc:"The OAuth client's secret, usually ${GOOGLE_OAUTH_CLIENT_SECRET}; shown back as __redacted__."`
	// Project is the client's project ID; the client ID carries only its number.
	Project string `yaml:"project,omitempty" json:"project,omitempty" desc:"The Google Cloud project ID the client was made in, such as acme-signin. Lets Ask Crewlet link the client's Credentials and Audience pages and that project's API pages. Optional."`
}

// googleOAuthClientID is an OAuth client ID: the project number, a hyphen and
// the client's own part.
var googleOAuthClientID = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[0-9]+-[a-z0-9]+\.apps\.googleusercontent\.com$`)
})

// validate holds an OAuth client to Google's shapes; required is whether its
// product is on, which then needs both values.
func (o *GoogleOAuthClient) validate(p *problems, here Path, required bool) {
	if o == nil {
		return
	}
	id := strings.TrimSpace(o.ClientID)
	switch {
	case id == "" && required:
		p.add(at(here, "client_id"), ErrMissing, "give the OAuth client's ID")
	case len(o.ClientID) > coord.MaxGrantAddressBytes:
		p.add(at(here, "client_id"), ErrOutOfRange, "is %d bytes, and the grant a sign-in keeps names a "+
			"client id of at most %d", len(o.ClientID), coord.MaxGrantAddressBytes)
	case id != "" && !googleOAuthClientID().MatchString(id):
		p.add(at(here, "client_id"), ErrUnknownValue, "%q is not an OAuth client ID: "+
			"<project number>-<id>.apps.googleusercontent.com", o.ClientID)
	}
	if project := strings.TrimSpace(o.Project); project != "" && !GoogleCloudProjectID(project) {
		p.add(at(here, "project"), ErrUnknownValue, "%q is not a Google Cloud project ID: the lowercase ID "+
			"on the project's dashboard, such as acme-signin", o.Project)
	}
	if strings.TrimSpace(o.ClientSecret) == "" && required {
		p.add(at(here, "client_secret"), ErrMissing, "give the OAuth client's secret, usually "+
			"${GOOGLE_OAUTH_CLIENT_SECRET}")
	}
}
