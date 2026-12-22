package artifactupload

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/artifacts"
)

// LatestContract asks for this engine's own contract
// ([artifacts.RuntimeContract]), resolved to that exact version at publish.
const LatestContract = "latest"

// ReleaseSet is the releases one embedded tree holds: the runtime contracts a
// page may pin, or the kit versions a page may link, each with the files it
// ships.
type ReleaseSet struct {
	versions []string

	// files is every file each release ships, by its path inside the
	// release's directory (`kit.css`, `fonts/geist-sans.woff2`): read from
	// the tree itself, so a file a release added or never had is answered
	// from what the origin serves rather than from a list kept by hand.
	files map[string]map[string]bool
}

// ReleasesIn is the releases a tree holds: one directory per exact version
// (`1.0.0/`), as the build embeds them and the artifact origin serves them. A
// tree with no such directory, or none at all, is a build serving no release,
// which is a set rather than an error: an engine built without the page runtime
// (package static) still boots, and refuses only what needs one.
func ReleasesIn(tree fs.FS) (ReleaseSet, error) {
	entries, err := fs.ReadDir(tree, ".")
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ReleaseSet{}, nil
	case err != nil:
		return ReleaseSet{}, fmt.Errorf("artifactupload: read the release tree: %w", err)
	}
	set := ReleaseSet{files: map[string]map[string]bool{}}
	for _, e := range entries {
		if _, exact := artifacts.ParseRelease(e.Name()); !exact || !e.IsDir() {
			continue
		}
		files, err := filesIn(tree, e.Name())
		if err != nil {
			return ReleaseSet{}, err
		}
		set.versions = append(set.versions, e.Name())
		set.files[e.Name()] = files
	}
	slices.SortFunc(set.versions, compareReleases)
	return set, nil
}

// filesIn is every regular file under one release's directory, by its path
// inside it.
func filesIn(tree fs.FS, release string) (map[string]bool, error) {
	files := map[string]bool{}
	err := fs.WalkDir(tree, release, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			files[strings.TrimPrefix(p, release+"/")] = true
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("artifactupload: read release %s: %w", release, err)
	}
	return files, nil
}

// Latest is the newest release, empty for none.
func (r ReleaseSet) Latest() string {
	if len(r.versions) == 0 {
		return ""
	}
	return r.versions[len(r.versions)-1]
}

// Serves reports whether version is one of the set.
func (r ReleaseSet) Serves(version string) bool { return slices.Contains(r.versions, version) }

// Ships reports whether release version ships file, a path inside its
// directory. A release the set does not hold ships nothing.
func (r ReleaseSet) Ships(version, file string) bool { return r.files[version][file] }

// Versions is every release served, oldest first.
func (r ReleaseSet) Versions() []string { return slices.Clone(r.versions) }

// compareReleases orders two exact versions numerically.
func compareReleases(a, b string) int {
	pa, _ := artifacts.ParseRelease(a)
	pb, _ := artifacts.ParseRelease(b)
	return slices.Compare(pa[:], pb[:])
}

// resolveContract is the exact contract a version of kind pins. An exact version
// asked for must be one this engine holds; `latest`, and a create that asks for
// nothing, take the engine's own ([artifacts.RuntimeContract]); any other
// publish that asks for nothing keeps the artifact's current pin. Only a framed
// kind runs the runtime: a native one pins no contract and refuses one.
//
// EVERY PAGE PINS A CONTRACT THIS ENGINE HOLDS, one declaring no capability
// included: the dashboard shows no page whose runtime never says hello, so a
// page stored without one would be published and never seen, on this engine or
// the next.
func (s *Service) resolveContract(kind artifacts.Kind, asked, current string, caps []artifacts.Capability) (string, error) {
	if !kind.Framed() {
		// A NATIVE KIND HAS NO PAGE to grant a capability to or run a
		// runtime in, so either is refused naming the kind, never stored as
		// a declaration nothing honours.
		switch {
		case asked != "":
			return "", fmt.Errorf("%w: a %s artifact runs no page runtime; publish it with no "+
				"contract", ErrContractUnknown, kind)
		case len(caps) > 0:
			return "", fmt.Errorf("%w: a %s artifact is drawn by the dashboard and declares no "+
				"capabilities, and the version declares %s", ErrInvalid, kind, capabilityList(caps))
		}
		return "", nil
	}
	contract, named := asked, true
	switch {
	case asked == LatestContract, asked == "" && current == "":
		contract, named = artifacts.RuntimeContract, false
	case asked == "":
		contract, named = current, false
	}
	if s.runtimes.Serves(contract) {
		return contract, nil
	}
	// WHOSE MISTAKE: a contract the publish names and this engine never served
	// is the author's to change. Anything else is the deployment's, and no
	// other publish would do better here.
	holdsOwn := s.runtimes.Serves(artifacts.RuntimeContract)
	_, exact := artifacts.ParseRelease(contract)
	why := artifacts.RuntimeMissing(contract, holdsOwn)
	if named && (holdsOwn || !exact) {
		return "", fmt.Errorf("%w: %s; `%s` names this engine's own", ErrContractUnknown, why,
			LatestContract)
	}
	return "", fmt.Errorf("%w: %s", ErrRuntimeMissing, why)
}

// checkCapabilities refuses a capability this build does not serve.
func checkCapabilities(caps []artifacts.Capability) error {
	for _, c := range caps {
		if !c.Valid() {
			return fmt.Errorf("%w: %q (this build serves %s)", ErrCapabilityUnknown, c,
				capabilityList(artifacts.Capabilities))
		}
	}
	return nil
}

func capabilityList(caps []artifacts.Capability) string {
	names := make([]string, len(caps))
	for i, c := range caps {
		names[i] = string(c)
	}
	return strings.Join(names, ", ")
}
