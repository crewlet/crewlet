package github_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/github"
)

// EVERY PERMISSION AND LEVEL GITHUB OFFERS AN AGENT, AND NOTHING ELSE.
//
// The catalogue is what the Agents tab offers and what the validator
// accepts, so a refusal here is a refusal a person reads: each case names
// what it must say.
func TestPermissionsAcceptOnlyWhatGitHubOffersAnAgent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		raw     map[string]string
		want    github.Permissions
		refuses string
	}{
		"every catalogue permission at write": {
			raw: map[string]string{
				"contents": "write", "issues": "write", "pull_requests": "write",
				"checks": "write", "actions": "write", "workflows": "write",
			},
			want: github.Permissions{
				"contents": "write", "issues": "write", "pull_requests": "write",
				"checks": "write", "actions": "write", "workflows": "write",
			},
		},
		"an empty level is No access": {
			raw:  map[string]string{"contents": "read", "issues": ""},
			want: github.Permissions{"contents": "read"},
		},
		"metadata is accepted and never stored": {
			raw:  map[string]string{"metadata": "read", "checks": "read"},
			want: github.Permissions{"checks": "read"},
		},
		"workflows has no read": {
			raw:     map[string]string{"contents": "write", "workflows": "read"},
			refuses: "Workflows offers No access or Read and write",
		},
		"workflows needs contents write": {
			raw:     map[string]string{"contents": "read", "workflows": "write"},
			refuses: "needs Contents (Read and write)",
		},
		"a denied permission": {
			raw:     map[string]string{"administration": "write"},
			refuses: "never granted to an agent",
		},
		"a permission outside the catalogue": {
			raw:     map[string]string{"pages": "read"},
			refuses: "the choices are Contents, Issues, Pull requests, Checks, Actions, Deployments, Workflows",
		},
		"an unknown level": {
			raw:     map[string]string{"issues": "admin"},
			refuses: `Issues offers No access, Read-only or Read and write, not "admin"`,
		},
		"metadata above read": {
			raw:     map[string]string{"metadata": "write"},
			refuses: "metadata is always Read-only",
		},
	} {
		got, problems := github.ParsePermissions(tc.raw)
		if tc.refuses != "" {
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.refuses) }) {
				t.Errorf("%s: problems = %q, want one saying %q", name, problems, tc.refuses)
			}
			continue
		}
		if len(problems) > 0 {
			t.Errorf("%s: refused %q", name, problems)
		}
		if !got.Equal(tc.want) {
			t.Errorf("%s: parsed %v, want %v", name, got, tc.want)
		}
	}
}

// WHAT A LEVEL NEEDS IS SOMETHING A SEAT CAN HOLD, and the validator refuses a
// grant that leaves it out: Workflows write needs Contents write.
func TestEveryNeedIsAPermissionASeatCanHold(t *testing.T) {
	t.Parallel()
	for _, p := range github.SeatPermissions {
		for _, level := range p.Levels {
			for _, need := range github.Needs(p.Key, level) {
				with, ok := github.LookupPermission(need.Key)
				if !ok || !with.Offers(need.Level) || need.Level == github.LevelNone || need.Why == "" {
					t.Errorf("%s %s needs %+v, which no seat can hold", p.Key, level, need)
				}
				raw := map[string]string{p.Key: string(level)}
				if _, problems := github.ParsePermissions(raw); len(problems) != 1 {
					t.Errorf("%v without %s was accepted: %v", raw, need.Key, problems)
				}
				raw[need.Key] = string(need.Level)
				if _, problems := github.ParsePermissions(raw); len(problems) != 0 {
					t.Errorf("%v was refused: %v", raw, problems)
				}
			}
		}
	}
	if needs := github.Needs(github.PermissionWorkflows, github.LevelWrite); len(needs) != 1 ||
		needs[0].Key != github.PermissionContents || needs[0].Level != github.LevelWrite {
		t.Errorf("Workflows write needs %+v, want Contents write", needs)
	}
}

// METADATA RIDES ON EVERY TOKEN AND EVERY MANIFEST, because without it a
// token cannot resolve a repository; a seat set to No access everywhere still
// asks for it.
func TestEveryTokenAsksForMetadata(t *testing.T) {
	t.Parallel()
	if got := (github.Permissions{}).Token(); got["metadata"] != "read" || len(got) != 1 {
		t.Errorf("an empty seat's token asks for %v", got)
	}
	got := github.Permissions{"issues": github.LevelWrite}.Token()
	if got["metadata"] != "read" || got["issues"] != "write" || len(got) != 2 {
		t.Errorf("token = %v", got)
	}
}

// A RAISE IS TOLD FROM A NARROWING: only a key whose level rises is a raise.
func TestRaises(t *testing.T) {
	t.Parallel()
	before := github.Permissions{"contents": "read", "issues": "write"}
	after := github.Permissions{"contents": "write", "issues": "read", "checks": "read", "workflows": "write"}
	if got := before.Raises(after); !slices.Equal(got, []string{"checks", "contents", "workflows"}) {
		t.Errorf("raises = %v", got)
	}
	if got := after.Raises(before); !slices.Equal(got, []string{"issues"}) {
		t.Errorf("raises back = %v, want only the key that rises", got)
	}
	if got := after.Raises(after); len(got) != 0 {
		t.Errorf("an unchanged seat raised %v", got)
	}
}

// WHAT A SEAT NEEDS AND WHAT IS HELD, by key and level, metadata included.
func TestShortNamesWhatIsNotHeld(t *testing.T) {
	t.Parallel()
	want := github.Permissions{"contents": "write", "issues": "read"}
	held := map[string]string{"contents": "read", "issues": "write"}
	if got := want.Short(held); !slices.Equal(got, []string{"contents", "metadata"}) {
		t.Errorf("short = %v", got)
	}
	held["contents"], held["metadata"] = "write", "read"
	if got := want.Short(held); len(got) != 0 {
		t.Errorf("short = %v with everything held", got)
	}
}

// THE SENTENCE USES GITHUB'S NAMES, in catalogue order.
func TestDescribeUsesGitHubsNames(t *testing.T) {
	t.Parallel()
	got := github.Permissions{"workflows": "write", "contents": "write", "issues": "read"}.Describe()
	if got != "Contents: Read and write, Issues: Read-only, Workflows: Read and write" {
		t.Errorf("describe = %q", got)
	}
	if got := (github.Permissions{}).Describe(); got != "No access" {
		t.Errorf("an empty seat reads %q", got)
	}
	if got := github.Names([]string{"pull_requests", "metadata", "pages"}); got != "Pull requests, Metadata and pages" {
		t.Errorf("names = %q", got)
	}
}

// reads, reviews and writes are three seats' permissions, for fixtures: one
// that changes nothing, one that writes about the code and not to it, and one
// that writes code.
func reads() github.Permissions {
	return github.Permissions{"contents": "read", "issues": "read", "pull_requests": "read",
		"checks": "read", "actions": "read", "deployments": "read"}
}

func reviews() github.Permissions {
	p := reads()
	p["issues"], p["pull_requests"] = "write", "write"
	return p
}

func writes() github.Permissions {
	p := reviews()
	p["contents"], p["checks"] = "write", "write"
	return p
}

// writesWorkflows is [writes] with the workflow files opted in to.
func writesWorkflows() github.Permissions {
	p := writes()
	p[github.PermissionWorkflows] = "write"
	return p
}
