package expo_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/expo"
	"github.com/crewlet/crewlet/internal/integration"
)

// probeWorld is the atlas's world with the shop project's builds, newest
// first, each carrying words the probe never asks for.
func probeWorld() *atlasWorld {
	w := newAtlasWorld()
	words := map[string]any{"gitCommitMessage": canaryText, "message": canaryText,
		"initiatingActor": map[string]any{"displayName": canaryText},
		"artifacts":       map[string]any{"buildUrl": "https://" + canaryText + ".example/a.ipa"}}
	build := func(platform, status, profile, version, number, updated string) map[string]any {
		b := map[string]any{"platform": platform, "status": status, "buildProfile": profile,
			"appVersion": version, "appBuildVersion": number, "updatedAt": updated}
		maps.Copy(b, words)
		return b
	}
	w.builds = map[string][]map[string]any{"@" + testAccountName + "/shop": {
		build("IOS", "FINISHED", "production", "1.4.0", "42", "2026-11-12T08:30:00.000Z"),
		build("ANDROID", "ERRORED", "production", "1.4.0", "117", "2026-11-12T08:10:00.000Z"),
		// A version somebody typed with a space is words, never a reading.
		build("IOS", "IN_PROGRESS", "preview", "1.5.0 beta", "43", "2026-11-11T17:00:00.000Z"),
		build("IOS", "CANCELED", "production", "1.3.9", "41", "2026-11-10T09:00:00.000Z"),
		build("ANDROID", "IN_QUEUE", "beta", "1.5.0", "118", "2026-11-12T09:00:00.000Z"),
	}}
	return w
}

func proberFor(t *testing.T, w *atlasWorld, edit ...func(*config.Company, config.MapSource)) *expo.Prober {
	t.Helper()
	in := w.input(t, edit...)
	p, err := expo.NewProber(in.Config, in.Env, in.HTTP)
	if err != nil {
		t.Fatalf("NewProber: %v", err)
	}
	return p
}

// EVERY EXPO PROBE IS DECLARED WHOLE, under the integration's own kind.
func TestEveryExpoProbeIsDeclaredWhole(t *testing.T) {
	t.Parallel()
	if len(expo.Probes()) == 0 {
		t.Fatal("Expo declares no probe")
	}
	for _, p := range expo.Probes() {
		if err := p.Check(); err != nil {
			t.Errorf("%s: %v", p.Name, err)
		}
		if p.Integration != string(integration.KindExpo) {
			t.Errorf("%s names integration %q", p.Name, p.Integration)
		}
	}
}

// THE BUILD PROBE ANSWERS THE LATEST BUILD OF ITS PLATFORM AND PROFILE, in
// typed values only: a field that holds words, or that has no build, is
// absent, and a build queued or running is pending.
//
// Mutation: drop the profile from the filter, and the preview build reads as
// production's; settle a running build, and it reads as finished with nothing.
func TestTheBuildProbeAnswersTheLatestBuildOfItsPlatformAndProfile(t *testing.T) {
	t.Parallel()
	w := probeWorld()
	p := proberFor(t, w)
	for _, tc := range []struct {
		target  map[string]string
		want    map[string]string
		said    string
		pending bool
	}{
		{map[string]string{"project": "shop", "platform": "ios"},
			map[string]string{"status": "FINISHED", "app_version": "1.4.0", "build_version": "42",
				"updated_at": "2026-11-12T08:30:00Z"},
			"The latest iOS build of shop is finished.", false},
		{map[string]string{"project": "shop", "platform": "android", "profile": "production"},
			map[string]string{"status": "ERRORED", "app_version": "1.4.0", "build_version": "117",
				"updated_at": "2026-11-12T08:10:00Z"},
			"The latest Android build of shop on profile production is errored.", false},
		{map[string]string{"project": "shop", "platform": "ios", "profile": "preview"},
			map[string]string{"status": "IN_PROGRESS", "build_version": "43", "updated_at": "2026-11-11T17:00:00Z"},
			"The latest iOS build of shop on profile preview is in progress.", true},
		{map[string]string{"project": "shop", "platform": "android", "profile": "beta"},
			map[string]string{"status": "IN_QUEUE", "app_version": "1.5.0", "build_version": "118",
				"updated_at": "2026-11-12T09:00:00Z"},
			"The latest Android build of shop on profile beta is in queue.", true},
		{map[string]string{"project": "shop", "platform": "android", "profile": "preview"},
			map[string]string{}, "Expo holds no Android build of shop on profile preview.", false},
		{map[string]string{"project": "gone", "platform": "ios"},
			map[string]string{}, "Expo holds no project gone on the account.", false},
	} {
		obs, err := p.Run(t.Context(), expo.ProbeBuild, tc.target)
		if err != nil {
			t.Fatalf("%v: %v", tc.target, err)
		}
		if !maps.Equal(obs.Values, tc.want) || obs.Said != tc.said || obs.Pending != tc.pending {
			t.Errorf("%v = %v %q pending %v, want %v %q %v", tc.target, obs.Values, obs.Said, obs.Pending,
				tc.want, tc.said, tc.pending)
		}
		for field, value := range obs.Values {
			if !check.Typed(value) || !slices.Contains(expo.Probes()[0].Fields, field) {
				t.Errorf("%v answered %s = %q, not a declared typed value", tc.target, field, value)
			}
		}
	}
	w.onlyExpo(t)
}

// A BUILD'S WORDS NEVER REACH A CHECK: no commit message, actor name or
// artifact address is asked for, so none is in the values or the sentence.
//
// Mutation: ask for gitCommitMessage in the query, and the query names it.
func TestABuildsWordsNeverReachTheObservation(t *testing.T) {
	t.Parallel()
	w := probeWorld()
	obs, err := proberFor(t, w).Run(t.Context(), expo.ProbeBuild, map[string]string{"project": "shop", "platform": "ios"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, said := range append(slices.Collect(maps.Values(obs.Values)), obs.Said) {
		if strings.Contains(said, canaryText) {
			t.Errorf("a build's words reached the observation: %q", said)
		}
	}
	query := w.queries["CrewletLatestBuild"]
	for _, field := range []string{"gitCommit", "message", "initiatingActor", "artifacts"} {
		if strings.Contains(query, field) {
			t.Errorf("the build probe asked for %s: %s", field, query)
		}
	}
}

// THE BUILD PROBE HOLDS ONLY WHILE THE ATLAS'S ROBOT IS A VIEWER AND NO
// AGENT'S, and a robot that is no longer one reads nothing.
//
// Mutation: skip the proof in Run, and a Developer robot reads the build.
func TestTheBuildProbeHoldsOnlyWhileTheAtlasRobotIsAViewer(t *testing.T) {
	t.Parallel()
	w := probeWorld()
	p := proberFor(t, w)
	if held, err := p.Holds(t.Context(), expo.ProbeBuild); !held || err != nil {
		t.Fatalf("a Viewer robot does not hold the build probe: %v %v", held, err)
	}
	w.setRole(w.atlasRobot.id, expo.RoleDeveloper)
	if held, err := p.Holds(t.Context(), expo.ProbeBuild); held || err != nil {
		t.Errorf("a Developer robot holds the build probe: %v %v", held, err)
	}
	if _, err := p.Run(t.Context(), expo.ProbeBuild, map[string]string{"project": "shop", "platform": "ios"}); err == nil ||
		slices.Contains(w.operations(), "CrewletLatestBuild") {
		t.Errorf("a Developer robot read a build: %v, after %v", err, w.operations())
	}

	agent := probeWorld()
	robot := agent.tokens[agent.agent.value].owner
	agent.setRole(robot, expo.RoleViewOnly)
	second := agent.mint(robot)
	p = proberFor(t, agent, func(_ *config.Company, env config.MapSource) { env["EXPO_ATLAS_TOKEN"] = second.value })
	if held, err := p.Holds(t.Context(), expo.ProbeBuild); held || err != nil {
		t.Errorf("an agent's robot holds the build probe: %v %v", held, err)
	}
}

// A PROBE OR A TARGET EXPO DOES NOT DECLARE IS REFUSED, before any call.
func TestAnUndeclaredExpoProbeIsRefused(t *testing.T) {
	t.Parallel()
	w := probeWorld()
	p := proberFor(t, w)
	if _, err := p.Holds(t.Context(), "deployment"); !errors.Is(err, check.ErrInvalid) {
		t.Errorf("Holds of an unknown probe = %v", err)
	}
	if _, err := p.Run(t.Context(), "deployment", map[string]string{"project": "shop"}); !errors.Is(err, check.ErrInvalid) {
		t.Errorf("Run of an unknown probe = %v", err)
	}
	if _, err := p.Run(t.Context(), expo.ProbeBuild, map[string]string{"project": "shop", "platform": "web"}); !errors.Is(err, check.ErrInvalid) {
		t.Errorf("Run on a platform Expo does not build = %v", err)
	}
	if ops := w.operations(); len(ops) > 0 {
		t.Errorf("a refused probe called Expo: %v", ops)
	}
}

// A RATE LIMIT EXPO KEEPS ANSWERING REACHES THE CALLER AS THE 429 IT IS, so a
// watch backs off.
func TestAnExpoRateLimitReachesTheCaller(t *testing.T) {
	t.Parallel()
	w := probeWorld()
	w.limited["CrewletLatestBuild"] = 10
	_, err := proberFor(t, w).Run(t.Context(), expo.ProbeBuild, map[string]string{"project": "shop", "platform": "ios"})
	if api, ok := errors.AsType[*expo.APIError](err); !ok || api.Status != 429 || api.Op != "CrewletLatestBuild" {
		t.Fatalf("a lasting rate limit = %v, want the 429", err)
	}
}

// A COMPANY THAT GAVE THE ATLAS NO TOKEN HAS NO EXPO PROBER, so no build probe
// is offered on an agent's robot.
func TestNoAtlasTokenIsNoExpoProber(t *testing.T) {
	t.Parallel()
	in := probeWorld().input(t, func(c *config.Company, _ config.MapSource) { c.Integrations.Expo.Atlas = nil })
	if _, err := expo.NewProber(in.Config, in.Env, in.HTTP); !errors.Is(err, integration.ErrNotConfigured) {
		t.Fatalf("NewProber with no atlas token = %v", err)
	}
}
