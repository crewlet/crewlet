package helperbuild_test

import (
	"debug/buildinfo"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
)

// A BOX PROGRAM IS BUILT BY THE RECIPE WHATEVER ITS CALLER'S ENVIRONMENT SAYS:
// static, for linux and the oldest CPU of its arch, with none of the caller's
// flags. The caller here asks for cgo, another OS, newer CPUs and the race
// detector, as a developer's or a test run's environment may, and each build's
// own record of its settings is read back. Not parallel: the caller's
// environment is the process's.
//
// Mutation, red: drop GOAMD64=v1 or GOFLAGS= from StaticEnv, or append it
// before the caller's environment rather than after.
func TestABoxProgramIsBuiltByTheRecipeWhateverItsCallersEnvironment(t *testing.T) {
	for key, value := range map[string]string{"CGO_ENABLED": "1", "GOOS": "windows", "GOAMD64": "v3",
		"GOARM64": "v9.0", "GOFLAGS": "-race"} {
		t.Setenv(key, value)
	}
	dir := t.TempDir()
	if err := helperbuild.Build(t.Context(), helperbuild.GoCommand(), dir); err != nil {
		t.Fatal(err)
	}
	for _, arch := range helperbuild.Archs {
		info, err := buildinfo.ReadFile(filepath.Join(dir, helperbuild.File(arch)))
		if err != nil {
			t.Fatalf("reading the %s build's record of how it was built: %v", arch, err)
		}
		got := map[string]string{}
		for _, setting := range info.Settings {
			got[setting.Key] = setting.Value
		}
		want := map[string]string{"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": arch, "-trimpath": "true"}
		switch arch {
		case "amd64":
			want["GOAMD64"] = "v1"
		case "arm64":
			want["GOARM64"] = "v8.0"
		default:
			t.Fatalf("no oldest CPU is known for %s: name it here and in StaticEnv", arch)
		}
		for key, value := range want {
			if got[key] != value {
				t.Errorf("the %s build has %s=%q, want %q: the caller's environment reached it", arch, key,
					got[key], value)
			}
		}
		if got["-race"] != "" {
			t.Errorf("the %s build was built with -race=%s, the caller's GOFLAGS", arch, got["-race"])
		}
	}
}
