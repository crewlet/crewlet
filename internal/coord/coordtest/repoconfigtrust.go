package coordtest

import (
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// ---- the repository configs each seat trusts --------------------------- //

// trust is seat's trust in repoKey's Antigravity config at the digest named
// from seed.
func (h *fleetHarness) trust(seat, repoKey, seed string) coord.RepoConfigTrust {
	return coord.RepoConfigTrust{Seat: seatID(seat), RepoKey: repoKey, Harness: repoconfig.AntigravityCLI,
		Digest: aDigest(seed), Repo: "web", Commit: strings.Repeat("a", 40), Branch: "main",
		Roots:  []coord.RepoConfigRoot{{Path: ".agents", Files: 3, Bytes: 2048}},
		Reason: "the hooks run the linter", By: seat, At: h.now()}
}

func (h *fleetHarness) putTrust(f coord.Fleet, t coord.RepoConfigTrust, version uint64) (coord.RepoConfigTrust, bool) {
	h.t.Helper()
	stored, wrote, err := f.PutRepoConfigTrust(h.ctx, t, version)
	if err != nil {
		h.t.Fatalf("PutRepoConfigTrust(%s of %s at %d): %v", t.Digest, t.RepoKey, version, err)
	}
	if wrote && stored.Version == 0 {
		h.t.Fatalf("PutRepoConfigTrust(%s) wrote and answered no version", t.RepoKey)
	}
	return stored, wrote
}

func (h *fleetHarness) trustsOf(f coord.Fleet, seat string) []coord.RepoConfigTrust {
	h.t.Helper()
	got, err := f.RepoConfigTrustsOf(h.ctx, seatID(seat))
	if err != nil {
		h.t.Fatalf("RepoConfigTrustsOf(%s): %v", seat, err)
	}
	return got
}

var (
	webRepo = coord.RepoConfigGitletKey(uuid.MustParse("0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"))
	apiRepo = repoconfig.RemotePrefix + "github.com/acme/api"
)

var repoConfigTrustCases = []fleetCase{{
	// TWO WRITERS TRUSTING ONE DIGEST make one record, the first's, which
	// the second cannot replace without having read it.
	name: "a trust is created once, whichever node creates it first",
	fn: func(h *fleetHarness) {
		nodes := h.nodes(2)
		first, wrote := h.putTrust(nodes[0], h.trust("swe", webRepo, "v1"), 0)
		if !wrote {
			h.t.Fatal("the first create was refused")
		}
		second := h.trust("swe", webRepo, "v1")
		second.Reason = "a later reason"
		if _, wrote := h.putTrust(nodes[1], second, 0); wrote {
			h.t.Fatal("a second create replaced the first node's record")
		}
		got := h.trustsOf(nodes[1], "swe")
		if len(got) != 1 || got[0].Reason != first.Reason || got[0].Version != first.Version {
			h.t.Fatalf("held %+v, want the first node's alone", got)
		}
	},
}, {
	// A TRUST IS REPLACED AND WITHDRAWN BY COMPARE-AND-SET on what was read:
	// a person's revoke of a trust since moved, or of none, is refused, and
	// a version of zero never deletes.
	name: "a trust is replaced or deleted only at the version read",
	fn: func(h *fleetHarness) {
		held, _ := h.putTrust(h.f, h.trust("swe", webRepo, "v1"), 0)
		again := h.trust("swe", webRepo, "v1")
		again.Reason = "re-read after the hook changed"
		moved, wrote := h.putTrust(h.f, again, held.Version)
		if !wrote || moved.Reason != again.Reason {
			h.t.Fatalf("the replace at the version read = %+v (%v)", moved, wrote)
		}
		if _, wrote := h.putTrust(h.f, h.trust("swe", webRepo, "v1"), held.Version); wrote {
			h.t.Fatal("a replace at a version since moved was written")
		}
		if _, wrote := h.putTrust(h.f, h.trust("swe", webRepo, "v9"), 99); wrote {
			h.t.Fatal("a replace of a trust nobody holds was written")
		}
		ref := moved.Ref()
		for _, version := range []uint64{0, held.Version} {
			if gone, err := h.f.DeleteRepoConfigTrust(h.ctx, ref, version); err != nil || gone {
				h.t.Fatalf("a delete at version %d = (%v, %v), want refused", version, gone, err)
			}
		}
		if got := h.trustsOf(h.f, "swe"); len(got) != 1 || got[0].Version != moved.Version {
			h.t.Fatalf("after refused deletes held %+v, want the replaced trust", got)
		}
		if gone, err := h.f.DeleteRepoConfigTrust(h.ctx, ref, moved.Version); err != nil || !gone {
			h.t.Fatalf("a delete at the version read = (%v, %v)", gone, err)
		}
		if got := h.trustsOf(h.f, "swe"); len(got) != 0 {
			h.t.Fatalf("after the delete held %+v", got)
		}
	},
}, {
	// THE TRUST IS THE SEAT'S OWN (its box's credentials run the config), and
	// each digest is its own record, so a seat on two branches holds both.
	name: "a seat's read sees only its own trusts, each digest apart",
	fn: func(h *fleetHarness) {
		h.putTrust(h.f, h.trust("swe", webRepo, "v1"), 0)
		h.putTrust(h.f, h.trust("swe", webRepo, "v2"), 0)
		h.putTrust(h.f, h.trust("swe", apiRepo, "a1"), 0)
		h.putTrust(h.f, h.trust("qa", webRepo, "v1"), 0)
		got := h.trustsOf(h.nodes(2)[1], "swe")
		if len(got) != 3 {
			h.t.Fatalf("swe's trusts are %+v, want its three", got)
		}
		for _, t := range got {
			if t.Seat != seatID("swe") || t.Harness != repoconfig.AntigravityCLI || t.Version == 0 {
				h.t.Errorf("swe's read answered %+v", t)
			}
		}
		if qa := h.trustsOf(h.f, "qa"); len(qa) != 1 || qa[0].Seat != seatID("qa") {
			h.t.Errorf("qa's trusts are %+v, want its one", qa)
		}
		if none := h.trustsOf(h.f, "ops"); len(none) != 0 {
			h.t.Errorf("a seat that trusts nothing read %+v", none)
		}
		all, err := h.f.ListRepoConfigTrusts(h.ctx)
		if err != nil || len(all) != 4 {
			h.t.Fatalf("every trust is %+v (%v), want four", all, err)
		}
	},
}, {
	// A WRITER'S DISPLAY WORDS ARE CUT, its naming fields refused: a trust of
	// an unknown harness, a root it does not read, a key no repository has
	// or a digest that is not one names nothing a launch could match.
	name: "a trust is held to its bounds and read back by every node in order",
	fn: func(h *fleetHarness) {
		nodes := h.nodes(2)
		long := h.trust("swe", webRepo, "v1")
		long.Repo = strings.Repeat("r", 3*coord.MaxRepoConfigRepoNameBytes)
		long.Branch = strings.Repeat("b", 3*coord.MaxRepoConfigBranchBytes)
		long.Reason = strings.Repeat("w", 3*coord.MaxRepoConfigReasonBytes)
		h.putTrust(nodes[0], long, 0)
		h.putTrust(nodes[0], h.trust("swe", apiRepo, "a1"), 0)
		got := h.trustsOf(nodes[1], "swe")
		// "git:" sorts before "gitlet:".
		if len(got) != 2 || got[0].RepoKey != apiRepo || got[1].RepoKey != webRepo {
			h.t.Fatalf("read %+v, want api's trust then web's, in repository key order", got)
		}
		if web := got[1]; len(web.Repo) > coord.MaxRepoConfigRepoNameBytes ||
			len(web.Branch) > coord.MaxRepoConfigBranchBytes || len(web.Reason) > coord.MaxRepoConfigReasonBytes {
			h.t.Errorf("a trust travelled with %d, %d and %d bytes of name, branch and reason",
				len(web.Repo), len(web.Branch), len(web.Reason))
		}
		bad := map[string]func(*coord.RepoConfigTrust){
			"an unknown harness":      func(t *coord.RepoConfigTrust) { t.Harness = "claude-code" },
			"a root it does not read": func(t *coord.RepoConfigTrust) { t.Roots[0].Path = ".claude" },
			"a root twice":            func(t *coord.RepoConfigTrust) { t.Roots = append(t.Roots, t.Roots[0]) },
			"no root":                 func(t *coord.RepoConfigTrust) { t.Roots = nil },
			"a digest past hex":       func(t *coord.RepoConfigTrust) { t.Digest = strings.ToUpper(t.Digest) },
			"a Gitlet key of no id":   func(t *coord.RepoConfigTrust) { t.RepoKey = coord.RepoConfigGitletPrefix + "web" },
			"a key of no kind":        func(t *coord.RepoConfigTrust) { t.RepoKey = "github.com/acme/api" },
			"a remote with a space":   func(t *coord.RepoConfigTrust) { t.RepoKey = apiRepo + " x" },
			"a commit that is no id":  func(t *coord.RepoConfigTrust) { t.Commit = "HEAD" },
			"past the files it holds": func(t *coord.RepoConfigTrust) { t.Roots[0].Files = repoconfig.MaxFiles + 1 },
			"nobody who trusted it":   func(t *coord.RepoConfigTrust) { t.By = "" },
			"a repository key too long": func(t *coord.RepoConfigTrust) {
				t.RepoKey = apiRepo + strings.Repeat("x", coord.MaxRepoConfigRepoKeyBytes)
			},
		}
		for what, spoil := range bad {
			t := h.trust("qa", apiRepo, "a1")
			spoil(&t)
			if _, wrote, err := h.f.PutRepoConfigTrust(h.ctx, t, 0); err == nil || wrote {
				h.t.Errorf("a trust with %s = (%v, %v), want refused", what, wrote, err)
			}
		}
		if qa := h.trustsOf(h.f, "qa"); len(qa) != 0 {
			h.t.Errorf("refused trusts left %+v", qa)
		}
	},
}}
