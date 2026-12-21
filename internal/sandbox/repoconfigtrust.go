package sandbox

import (
	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// A REPOSITORY'S OWN HARNESS CONFIG LOADS ONLY AT A DIGEST ITS SEAT TRUSTED
// (internal/repoconfig): the engine reads the seat's trusts for the harness its
// launch picked ([LaunchRequest.RepoConfig]), and the launch hands them to the
// run with the key of each Gitlet repository it grants ([RunRequest.RepoConfig]).
// The files live in the box alone, so the box digests each checkout at start
// and loads one only where its key and digest are among these.

// RepoConfigTrusts is a seat's trust in repositories' own config for one
// harness, as a launch reads it.
type RepoConfigTrusts struct {
	// Harness is the harness the trusts are for: the one the launch runs.
	Harness repoconfig.Harness

	// Unread says the seat's trusts could not be read, so its run loads no
	// checkout's config and says why. Never an empty Trusted in its place,
	// which would tell the run its seat trusts nothing.
	Unread bool

	// Trusted is every repository key and digest the seat trusts for Harness,
	// in the store's order; empty where Unread.
	Trusted []RepoConfigTrusted
}

// RepoConfigTrusted is one trusted digest of one repository's config: its
// key (coord.RepoConfigGitletKey, or repoconfig.RemoteKey for a remote) and
// the digest (repoconfig.Digest).
type RepoConfigTrusted struct {
	RepoKey string
	Digest  string
}

// RepoConfigLaunch is what a run is handed of its seat's trusts: the launch's
// read of them, and Gitlet, the key of each Gitlet repository the run is
// granted by the directory the box is given it in ([RunRepo.Repo]). The key
// comes from the grant's id, as the tool a seat trusts through files it, never
// from a checkout's remote, whose name a rename changes.
type RepoConfigLaunch struct {
	RepoConfigTrusts
	Gitlet map[string]string
}

// repoConfigLaunch is trusts as a run granted repos is handed them, nil where
// the launch carries none.
func repoConfigLaunch(trusts *RepoConfigTrusts, repos []RunRepo) *RepoConfigLaunch {
	if trusts == nil {
		return nil
	}
	out := &RepoConfigLaunch{RepoConfigTrusts: *trusts}
	for _, r := range repos {
		// A grant whose id does not parse is never keyed, as the tool refuses
		// to file a trust for it: its checkout loads nothing.
		id, err := uuid.Parse(r.RepoID)
		if err != nil {
			continue
		}
		if out.Gitlet == nil {
			out.Gitlet = make(map[string]string, len(repos))
		}
		out.Gitlet[r.Repo] = coord.RepoConfigGitletKey(id)
	}
	return out
}
