package engine

import (
	"cmp"
	"strings"

	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// signsGitIn has the run's git sign in to host by the file at path
// ([seataccess.BoxFile.Git]), its commits there by whom kind's integration names, or
// by the seat as Gitlet's name it ([authorOf]) where it names nobody git would write.
func (r *runEnv) signsGitIn(c *Company, seat *org.Role, kind integration.Kind, path string,
	host *seataccess.GitHost, read func(name string) (string, bool)) {

	address := host.Address.Fill(read)
	if len(address.Missing) > 0 || address.Whole() == "" {
		return
	}
	name, email := authorOf(seat.Handle(), seat.Name, seat.Email, codeInForceAt(c).IdentityDomainResolved())
	if host.Name != nil {
		theirName, theirEmail, why := gitIdentity(host, read)
		if why == "" {
			name, email = theirName, theirEmail
		} else {
			if r.left == nil {
				r.left = map[integration.Kind]string{}
			}
			r.left[kind] = "whom the agent's commits at " + host.Said() + " are by, so they are by its own name: " + why
		}
	}
	r.gitHosts = append(r.gitHosts, sandbox.GitHost{Address: strings.TrimRight(address.Whole(), "/"), SignIn: path, Name: name, Email: email})
}

// gitIdentity is whom host says the seat's commits there are by, and why git can write
// no commit so.
func gitIdentity(host *seataccess.GitHost, read func(name string) (string, bool)) (name, email, why string) {
	for _, part := range []struct {
		of   seataccess.BoxValue
		into *string
	}{{host.Name, &name}, {host.Email, &email}} {
		fill := part.of.Fill(read)
		*part.into = fill.Whole()
		reason := cmp.Or(fill.Left, strings.Join(fill.Missing, ", "))
		if refused := gitproc.IdentityRefusal(fill.Whole()); reason == "" && refused != "" {
			reason = "it " + refused
		}
		why = cmp.Or(why, reason)
	}
	return name, email, why
}
