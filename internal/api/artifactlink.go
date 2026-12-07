package api

import (
	"net/http"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/artifacts"
)

// artifactLinkPattern is an artifact's link on the company's own address
// (ADR-0200), by its label or its id.
const artifactLinkPattern = "GET " + artifacts.LinkPrefix + "{ref}"

// artifactLink answers an artifact's link: the artifact's standalone page in
// the dashboard, under the deployment's external address, which signs a
// browser in first where it holds no session and then frames the artifact on
// the artifacts origin.
//
// IT DECIDES NOTHING, so it is exempt from the guard like the shell it leads
// to. The page's own reads ask the authority table as the person signed in, and
// answer an artifact nothing holds and one the reader has no relation to alike;
// a link that told those apart, or a signed-out browser from either, would be
// the existence oracle those reads refuse to be.
type artifactLink struct {
	// base is `api.external_url` without its trailing slash, so a page opens
	// behind a proxy that serves the engine under a path.
	base string
}

func (l artifactLink) serve(w http.ResponseWriter, r *http.Request) {
	id, err := artifacts.ParseRef(r.PathValue("ref"))
	if err != nil {
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeNotFound, map[string]string{
			"detail": "This link names no artifact. Check that it was copied whole."})
		return
	}
	http.Redirect(w, r, l.page(id), http.StatusFound)
}

// page is id's standalone page in the dashboard.
func (l artifactLink) page(id artifacts.ID) string {
	return l.base + auth.PathDashboard + "#/artifacts/" + id.String() + "/standalone"
}
