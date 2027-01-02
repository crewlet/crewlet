package modulecatalog_test

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/modulecatalog"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
)

// TestMain lets this binary be the worker a host starts from it.
func TestMain(m *testing.M) {
	host.DispatchIfWorker()
	m.Run()
}

// programs is a node that keeps what it is given to compile, where had is, and answers says.
type programs struct {
	says error
	had  *[]host.Program
}

func (p programs) Prepare(ctx context.Context, program host.Program) error {
	if p.had == nil {
		return p.says
	}
	*p.had = append(*p.had, program)
	file, err := program.Open(ctx)
	if err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, file); err != nil {
		return err
	}
	return p.says
}

// metered is a folder that lists the meter, which brings a program: a WebAssembly module
// of nothing, which no node could start.
func metered(t *testing.T, s *shelf) fstest.MapFS {
	t.Helper()
	definition, err := os.ReadFile("../testdata/meter.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, version, _ := strings.Cut(string(definition), "\nversion: ")
	version, _, _ = strings.Cut(version, "\n")
	digest := s.packed(t, version, pack.Files{Definition: definition, Program: []byte("\x00asm\x01\x00\x00\x00")})
	return fstest.MapFS{"meter.yaml": catalog(version, digest)["tracker.yaml"]}
}

// catalog is a folder that lists the tracker at each version, by its digest.
func catalog(versions ...string) fstest.MapFS {
	file := "publisher: Acme\nsource: " + source + "\nversions:\n"
	for i := 0; i < len(versions); i += 2 {
		file += "  " + versions[i] + ": {published: 2026-12-14, digest: \"" + versions[i+1] + "\"}\n"
	}
	return fstest.MapFS{"tracker.yaml": {Data: []byte(file)}}
}

// EVERY LISTED VERSION IS HELD TO WHAT A NODE HOLDS IT TO, and every one that this
// engine refuses is named, beside what is wrong with the list itself.
func TestEveryVersionThisEngineRefusesIsNamed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, everyVersionThisEngineRefusesIsNamed)
}

func everyVersionThisEngineRefusesIsNamed(t *testing.T) {
	s := newShelf()
	folder := catalog(
		"1.4.0", s.published(t, "1.4.0"),
		"1.5.0", s.published(t, "1.5.0", "\ncategory: work\n", "\ncategory: work\nflavour: mint\n"),
		"1.6.0", "sha256:"+strings.Repeat("0", 64),
		"1.7.0", s.published(t, "1.7.0", "\ncategory: work\n", "\ncategory: work\nflavour: salt\n"),
	)
	_, err := modulecatalog.Build(t.Context(), folder, s, programs{}, monday, modulecatalog.Options{})
	if err == nil {
		t.Fatal("a list with versions nobody can install is built")
	}
	said := err.Error()
	for _, want := range []string{"this engine refuses tracker 1.5.0: ", "this engine refuses tracker 1.7.0: ", "flavour",
		"version 1.6.0: " + registry.ErrNotFound.Error()} {
		if !strings.Contains(said, want) {
			t.Errorf("it does not say %q:\n%s", want, said)
		}
	}
	if strings.Contains(said, "1.4.0") {
		t.Errorf("it faults a version that is sound:\n%s", said)
	}
}

// A PROGRAM NO NODE COULD START is refused where it is listed, by the host that
// would run it, and not at the first question a company's node asks it.
func TestAProgramNoNodeCouldStartIsRefused(t *testing.T) {
	t.Parallel()
	s := newShelf()
	folder := metered(t, s)
	node := host.New(host.Config{Dir: t.TempDir()})
	t.Cleanup(node.Close)
	_, err := modulecatalog.Build(t.Context(), folder, s, node, monday, modulecatalog.Options{})
	var refused *modulecatalog.Refusal
	if !errors.As(err, &refused) || refused.Module != "meter" || !strings.Contains(err.Error(), "is a library") {
		t.Errorf("a program that is none says %v", err)
	}
}

func TestAProgramIsCompiledAsTheModules(t *testing.T) {
	t.Parallel()
	s := newShelf()
	folder := metered(t, s)
	folder["tracker.yaml"] = catalog("1.4.0", s.published(t, "1.4.0"))["tracker.yaml"]
	var had []host.Program
	if _, err := modulecatalog.Build(t.Context(), folder, s, programs{had: &had}, monday, modulecatalog.Options{}); err != nil {
		t.Fatal(err)
	}
	if len(had) != 1 || had[0].Module != "meter" || len(had[0].SHA256) != 64 || had[0].Protocol != 1 {
		t.Errorf("a node was given %+v", had)
	}
	// WHAT IS WRONG WITH THIS MACHINE is no word on the module.
	for name, says := range map[string]error{
		"a full disk":              errors.New("no space left"),
		"a build that was cut off": &host.RunError{Reason: host.NotReady, Why: "it is still getting ready", Err: context.Canceled},
	} {
		_, err := modulecatalog.Build(t.Context(), folder, s, programs{says: says}, monday, modulecatalog.Options{})
		if refused := (*modulecatalog.Refusal)(nil); err == nil || errors.As(err, &refused) || !strings.Contains(err.Error(), "this machine could not compile") {
			t.Errorf("%s says %v", name, err)
		}
	}
}

// answering is a registry whose answer to every question is err.
type answering struct {
	*shelf
	err   error
	asked int
}

func (a *answering) Fetch(context.Context, registry.Reference, string) ([]byte, error) {
	a.asked++
	return nil, a.err
}

// A REGISTRY'S NO IS A FAULT OF THE LIST that is checked: nobody is told to run it again, and
// the engine has no part in it. Not found is that once the patience is spent, and other bytes
// at once.
func TestWhatARegistryDoesNotHaveIsTheListsFault(t *testing.T) {
	t.Parallel()
	digest := "sha256:" + strings.Repeat("0", 64)
	missing := func(version, answered string) string {
		return "tracker.yaml: version " + version + ": " + registry.ErrNotFound.Error() + " with the digest " + digest + answered +
			": correct the digest (crewlet module push prints it), or make the package public"
	}
	for _, c := range []struct {
		no     error
		says   string
		asked  int
		waited time.Duration
	}{
		// ALL OF THEM ARE ASKED FOR AGAIN TOGETHER, and waited for once.
		{&registry.NotFound{Answer: "404"}, missing("1.5.0", " (it answered 404)") + "\n" + missing("1.4.0", " (it answered 404)"), 8, time.Minute},
		{registry.ErrNotFound, missing("1.5.0", "") + "\n" + missing("1.4.0", ""), 8, time.Minute},
		{registry.ErrOtherBytes, "tracker.yaml: version 1.5.0: " + registry.ErrOtherBytes.Error() + "\n" +
			"tracker.yaml: version 1.4.0: " + registry.ErrOtherBytes.Error(), 2, 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			from, began := &answering{shelf: newShelf(), err: c.no}, time.Now()
			_, err := modulecatalog.Build(t.Context(), catalog("1.5.0", digest, "1.4.0", digest), from, programs{}, monday, modulecatalog.Options{})
			if err == nil || err.Error() != c.says {
				t.Errorf("it says %v, want %q", err, c.says)
			}
			if waited := time.Since(began); from.asked != c.asked || waited != c.waited {
				t.Errorf("%v: it asked %d times in %s, want %d in %s", c.no, from.asked, waited, c.asked, c.waited)
			}
			away, refused := (*modulecatalog.Unfetched)(nil), (*modulecatalog.Refusal)(nil)
			if errors.As(err, &away) || errors.As(err, &refused) {
				t.Errorf("%v is taken for a registry that is away, or for the engine's refusal", err)
			}
		})
	}
}

// flaky is a registry that answers its first few questions with says.
type flaky struct {
	*shelf
	says        error
	away, asked int
}

func (f *flaky) Fetch(ctx context.Context, r registry.Reference, digest string) ([]byte, error) {
	if f.asked++; f.asked <= f.away {
		return nil, f.says
	}
	return f.shelf.Fetch(ctx, r, digest)
}

// A REGISTRY THAT DOES NOT ANSWER, or says for a moment that it has no such package,
// is asked again, for a while that the whole build shares: one that is away is not
// waited for anew at each version.
func TestARegistryThatIsAwayIsAskedAgain(t *testing.T) {
	t.Parallel()
	down := errors.New("the registry answered 503")
	for _, c := range []struct {
		name        string
		no          error
		away, asked int
		waited      time.Duration
		says        string
	}{
		{"it comes back", down, 2, 4, 20 * time.Second, ""},
		{"it has the package after all", &registry.NotFound{Answer: "404"}, 1, 3, 5 * time.Second, ""},
		{"it stays away", down, 99, 5, time.Minute, "could not fetch tracker 1.4.0: the registry answered 503"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newShelf()
				folder := catalog("1.5.0", s.published(t, "1.5.0"), "1.4.0", s.published(t, "1.4.0"))
				from, began := &flaky{shelf: s, says: c.no, away: c.away}, time.Now()
				_, err := modulecatalog.Build(t.Context(), folder, from, programs{}, monday, modulecatalog.Options{})
				if (err == nil) != (c.says == "") || err != nil && !strings.Contains(err.Error(), c.says) {
					t.Errorf("it says %v, want %q", err, c.says)
				}
				if waited := time.Since(began); waited != c.waited || from.asked != c.asked {
					t.Errorf("it asked %d times in %s, want %d in %s", from.asked, waited, c.asked, c.waited)
				}
			})
		})
	}
}
