package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// stateSignIn states c's sign-in in the home's settings and names its provider, where the
// profile has the call state one ([harnessprofile.Profile.HostSignIn]): each key stands
// beside its own address, as in a box.
//
// THE FILE IS THIS CALL'S ALONE: a harness that states one keeps a daemon for its home, so
// the home takes one call at a time ([harnessprofile.HomeDaemon]) and every call finds it
// seeded anew. WHAT IS STATED STAYS THERE AFTER THE CALL, on purpose: it names variables and
// holds no value, and the next call's seed writes the file whole.
func (p *Provider) stateSignIn(ctx context.Context, c *Checkout) error {
	under := func(rel string) (string, error) { return harnessprofile.UnderRoot(c.Home, rel) }
	at, err := p.profile.HostSignIn(childEnv(p.profile, c, p.callEnv(), p.auth), p.profile.EffortModel(p.model, p.effort), func(rel string) ([]byte, error) {
		file, err := under(rel)
		if err != nil {
			return nil, err
		}
		content, err := os.ReadFile(file) //nolint:gosec // a path of the profile's under the seat's home
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return content, err
	}, func(names []string) (map[string]string, error) { return p.providerNames(ctx, c, names) })
	if err != nil {
		return fmt.Errorf("harness: stating the call's sign-in: %w", err)
	}
	if at.Unsaid != nil {
		log.WarnContext(ctx, "harness_provider_unsaid", "provider", p.key, "error", at.Unsaid,
			"effect", "the call goes on with no address of its sign-in stated in the harness's settings")
	}
	for _, arg := range p.profile.ProviderArgs {
		if at.Says != "" {
			c.says = append(c.says, strings.ReplaceAll(arg, "{provider}", at.Says))
		}
	}
	if at.Variable != "" {
		c.names = map[string]string{at.Variable: at.Provider}
	}
	if at.Content == nil {
		return nil
	}
	file, err := under(at.Path)
	if err != nil {
		return err
	}
	if err := os.WriteFile(file, at.Content, 0o600); err != nil {
		return fmt.Errorf("harness: stating the call's sign-in in %q: %w", file, err)
	}
	return nil
}

// errNoNames is a harness that ended well and didn't say whose the names it was asked are.
var errNoNames = errors.New("it gave no answer this build reads")

// providerNames is which provider the harness in c's home takes each of names for, by its own
// table ([harnessprofile.ProviderNamesScript]): one it doesn't know is left out. ASKED FOR EACH
// CALL that uses such a name: the harness may be another release by the next one. The empty name is
// the one it picks for the call, by the keys its entry's environment and home have.
func (p *Provider) providerNames(ctx context.Context, c *Checkout, names []string) (map[string]string, error) {
	if len(p.profile.ProviderNamesArgs) == 0 {
		return nil, nil
	}
	captures, err := p.ws.capturesDir()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(captures, "names-")
	if err != nil {
		return nil, fmt.Errorf("harness: preparing to ask for a provider's names: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	script := filepath.Join(dir, "provider_names.py")
	if err = os.WriteFile(script, harnessprofile.ProviderNamesScript, 0o600); err != nil {
		return nil, fmt.Errorf("harness: preparing to ask for a provider's names: %w", err)
	}
	asked, err := json.Marshal(names)
	if err != nil {
		return nil, fmt.Errorf("harness: preparing to ask for a provider's names: %w", err)
	}
	said, err := p.runAuxiliary(ctx, auxiliary{args: append(slices.Clone(p.profile.ProviderNamesArgs), script, string(asked)),
		dir: dir, outDir: dir, env: p.homeEnv(c.Home, c.Cache), limit: p.startLimit(auxiliaryTimeout)})
	if err != nil {
		return nil, err
	}
	ids, ok := harnessprofile.ProviderNamesSaid(said)
	if !ok {
		return nil, errNoNames
	}
	return ids, nil
}
