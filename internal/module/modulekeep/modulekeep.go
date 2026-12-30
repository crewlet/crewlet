// Package modulekeep finds the package of a module the company's settings name,
// and keeps it for as long as they may.
//
// # Three places, in one order
//
// [Packages.Definition] looks in this node's own folder, then in the company's object
// store, then in the registry the package was published to. The digest the
// settings pin names the same bytes in all three, and each place's bytes are
// held to it, so which one answered changes nothing but how long it took.
//
//   - THE NODE'S OWN FOLDER is why a node starts with a module in its settings
//     while the object store is still coming up.
//   - THE OBJECT STORE is why an installed module needs no registry.
//   - THE REGISTRY is asked for a package the company doesn't keep yet, or no
//     longer has. A store that DOESN'T ANSWER is not one that has nothing: it
//     refuses the change, since [Packages.Keep] could not keep it there either.
//
// # Keeping is apart from reading
//
// A change is checked before it is saved, and a check may be all anybody
// wanted. So a read writes only the node's own copy, and [Packages.Keep], asked
// as the change is saved, writes the company's.
//
// # How long
//
// The company keeps what its settings name, and [Packages.Settle] lets go of
// the rest: a package they stopped naming is marked, and goes once every
// settings version that named it has.
package modulekeep

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
	"github.com/crewlet/crewlet/internal/nativelib"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Rows is what the company keeps, on the artifacts log.
type Rows interface {
	Module(ctx context.Context, hash objstore.Hash, fresh statelog.Freshness) (artifactsdomain.ModulePackage, error)
	Modules(ctx context.Context, after objstore.Hash, fresh statelog.Freshness) ([]artifactsdomain.ModulePackage, error)
	KeepModule(ctx context.Context, c artifactsdomain.Call, uploaded objstore.Object) (artifactsdomain.Written, error)
	HoldModule(ctx context.Context, c artifactsdomain.Call, hash objstore.Hash) (artifactsdomain.Written, error)
	ReleaseModule(ctx context.Context, c artifactsdomain.Call, hash objstore.Hash) (artifactsdomain.Written, error)
	RemoveModule(ctx context.Context, c artifactsdomain.Call, hash objstore.Hash, releasedBy time.Time) (artifactsdomain.Written, error)
}

// Objects is the company's object store.
type Objects interface {
	Put(ctx context.Context, r io.Reader, limit int64, m objstore.PutMeta) (objstore.Object, error)
	Open(ctx context.Context, o objstore.Object) (io.ReadCloser, error)
}

// Registry is where a package was published.
type Registry interface {
	Resolve(ctx context.Context, r registry.Reference) (string, error)
	Fetch(ctx context.Context, r registry.Reference, digest string) ([]byte, error)
}

// Dir is a node's own folder of packages: beside its database, on the volume
// that outlives a restart, or in the cache of a node that has no database file.
func Dir(storePath string) string {
	if storePath == "" || strings.HasPrefix(storePath, ":memory:") {
		return filepath.Join(nativelib.CacheRoot(), "crewlet-modules")
	}
	return filepath.Join(filepath.Dir(storePath), "modules")
}

// Packages is the packages of the company's modules, as one process reaches
// them. A place it has none of is left nil and passed over: a command beside a
// stopped node reaches that node's folder and the registry, and a node that is
// starting its folder alone.
type Packages struct {
	// Dir is the node's own folder of them ([Dir]), made as the first one
	// arrives. Empty for a command that is to leave nothing behind.
	Dir string

	// Rows and Objects are the company's copies, both or neither.
	Rows    Rows
	Objects Objects

	Registry Registry
	Log      *slog.Logger

	// read is every package read so far, by digest ([known]). One digest is
	// one definition for ever, and every settings change asks for them all.
	read sync.Map
}

// known is what is kept in memory of a package: all but its program.
type known struct {
	definition *module.Definition
	page       Page
}

// Page is what a person is shown of a module beside its definition.
type Page struct {
	// Logo is an SVG file and Readme Markdown, both somebody else's.
	Logo, Readme string

	// Licence is its licence's name.
	Licence string
}

// Definition is the definition of one module the settings name, read from the
// nearest place that has its package ([config.ModuleReader]).
func (p *Packages) Definition(ctx context.Context, _ string, m config.Module) (*module.Definition, error) {
	k, err := p.known(ctx, m)
	return k.definition, err
}

// Page is what a person is shown of one module the settings name.
func (p *Packages) Page(ctx context.Context, m config.Module) (Page, error) {
	k, err := p.known(ctx, m)
	return k.page, err
}

// Program opens the file of the program one module the settings name brings
// ([module.Program.SHA256]).
func (p *Packages) Program(ctx context.Context, m config.Module) (io.ReadCloser, error) {
	archive, err := p.archive(ctx, m)
	if err != nil {
		return nil, err
	}
	files, err := pack.Read(archive)
	if err != nil {
		return nil, err
	}
	if files.Program == nil {
		return nil, errors.New("its package holds no program")
	}
	return io.NopCloser(bytes.NewReader(files.Program)), nil
}

func (p *Packages) known(ctx context.Context, m config.Module) (known, error) {
	if k, ok := p.read.Load(m.Digest); ok {
		return k.(known), nil //nolint:forcetypeassert,errcheck // Only this method stores one.
	}
	archive, err := p.archive(ctx, m)
	if err != nil {
		return known{}, err
	}
	d, files, err := pack.Open(archive)
	if err != nil {
		return known{}, err
	}
	k := known{definition: d, page: Page{Logo: string(files.Logo), Readme: string(files.Readme), Licence: files.LicenceName()}}
	p.read.Store(m.Digest, k)
	return k, nil
}

func (p *Packages) archive(ctx context.Context, m config.Module) ([]byte, error) {
	hash, err := hashOf(m.Digest)
	if err != nil {
		return nil, err
	}
	if archive := p.local(ctx, hash); archive != nil {
		return archive, nil
	}
	archive, err := p.stored(ctx, hash)
	switch {
	case err == nil:
	case errors.Is(err, artifactsdomain.ErrModuleNotKept), errors.Is(err, objstore.ErrNotFound),
		errors.Is(err, objstore.ErrCorrupt):
		if archive, err = p.published(ctx, m); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("read its package from the company's object store: %w", err)
	}
	p.write(ctx, hash, archive)
	return archive, nil
}

// Look answers how the settings would name the version published at address,
// and what it is. Nothing is installed: this node has read it.
func (p *Packages) Look(ctx context.Context, address string) (config.Module, *module.Definition, error) {
	r, err := registry.ParsePinned(address)
	if err != nil {
		return config.Module{}, nil, err
	}
	digest, err := p.Registry.Resolve(ctx, r)
	if err != nil {
		return config.Module{}, nil, err
	}
	source := registry.Reference{Host: r.Host, Repository: r.Repository}
	m := config.Module{Source: source.String(), Digest: digest}
	d, err := p.Definition(ctx, "", m)
	if err != nil {
		return config.Module{}, nil, err
	}
	// THE VERSION IS THE PACKAGE'S, not the tag's: somebody may have asked
	// for `latest`, and the settings are held to what the package says.
	m.Version = d.Version
	return m, d, nil
}

// Take is [Packages.Add] for a package the whole company is to have: the change
// that installs it may be sent to another node.
func (p *Packages) Take(ctx context.Context, archive []byte) (config.Module, *module.Definition, error) {
	digest, d, _, err := p.Add(archive)
	if err != nil {
		return config.Module{}, nil, err
	}
	m := config.Module{Version: d.Version, Digest: digest}
	if err := p.keep(ctx, m); err != nil {
		return config.Module{}, nil, fmt.Errorf("%w: %w", ErrNotKept, err)
	}
	return m, d, nil
}

// ErrNotKept is a sound package the company's object store did not take.
var ErrNotKept = errors.New("the company's object store did not take the package")

// Add takes a package handed to this node as a file, and answers its digest and
// what it holds. It is the node's own until a change names it.
func (p *Packages) Add(archive []byte) (string, *module.Definition, pack.Files, error) {
	d, files, err := pack.Open(archive)
	if err != nil {
		return "", nil, pack.Files{}, err
	}
	digest := pack.Digest(archive)
	hash, err := hashOf(digest)
	if err != nil {
		return "", nil, pack.Files{}, err
	}
	if err := p.save(hash, archive); err != nil {
		return "", nil, pack.Files{}, fmt.Errorf("keep the file on this node: %w", err)
	}
	return digest, d, files, nil
}

// Keep has the company keep every package modules names, uploading those it
// doesn't yet. Asked before the change that names them is published, so no node
// meets a module whose package only this one has.
func (p *Packages) Keep(ctx context.Context, modules map[string]config.Module) error {
	for _, name := range slices.Sorted(maps.Keys(modules)) {
		if err := p.keep(ctx, modules[name]); err != nil {
			return config.ModuleUnavailable(name, fmt.Errorf("its package could not be kept for the company, so nothing was changed: %w", err))
		}
	}
	return nil
}

// byEngine is who the rows say kept a package: who changed the settings is
// recorded with the change.
func byEngine() artifactsdomain.Call {
	return artifactsdomain.Call{Authority: artifacts.Authority{
		Actor: iam.Actor{Name: "modules", Kind: iam.ActorSystem}, Role: artifacts.RoleOwner}}
}

func (p *Packages) keep(ctx context.Context, m config.Module) error {
	hash, err := hashOf(m.Digest)
	if err != nil {
		return err
	}
	if p.Rows == nil {
		return errNoStore
	}
	_, err = p.Rows.HoldModule(ctx, byEngine(), hash)
	if !errors.Is(err, artifactsdomain.ErrModuleNotKept) {
		return err
	}
	archive, err := p.archive(ctx, m)
	if err != nil {
		return err
	}
	object, err := p.Objects.Put(ctx, bytes.NewReader(archive), pack.MaxArchive,
		objstore.PutMeta{ContentType: "application/gzip"})
	if err != nil {
		return err
	}
	_, err = p.Rows.KeepModule(ctx, byEngine(), object)
	return err
}

// errNoStore is a process that reaches no object store.
var errNoStore = errors.New("this process does not reach the company's object store")

// Settle makes the company keep what its current settings name: it holds each
// such package, marks one they stopped naming, and removes one marked at or
// before cutoff, which no settings version kept since then names. It reports
// how many went.
func (p *Packages) Settle(ctx context.Context, current map[string]config.Module, cutoff time.Time) (int64, error) {
	named := map[objstore.Hash]bool{}
	for _, m := range current {
		if hash, err := hashOf(m.Digest); err == nil {
			named[hash] = true
		}
	}
	var removed int64
	for after := objstore.Hash(""); ; {
		page, err := p.Rows.Modules(ctx, after, statelog.Freshness{Level: statelog.ReadSession})
		if err != nil || len(page) == 0 {
			return removed, err
		}
		for _, row := range page {
			after = row.Object.Hash
			switch {
			case named[after] && !row.ReleasedAt.IsZero():
				_, err = p.Rows.HoldModule(ctx, byEngine(), after)
			case named[after]:
			case row.ReleasedAt.IsZero():
				_, err = p.Rows.ReleaseModule(ctx, byEngine(), after)
			case !row.ReleasedAt.After(cutoff):
				if _, err = p.Rows.RemoveModule(ctx, byEngine(), after, cutoff); err == nil {
					removed++
				}
			}
			if err != nil {
				return removed, err
			}
		}
	}
}

// stored is the company's own copy.
func (p *Packages) stored(ctx context.Context, hash objstore.Hash) ([]byte, error) {
	if p.Rows == nil {
		return nil, artifactsdomain.ErrModuleNotKept
	}
	// SESSION, so a package this node just had kept, or was just told of, is
	// waited for rather than fetched again.
	kept, err := p.Rows.Module(ctx, hash, statelog.Freshness{Level: statelog.ReadSession})
	if err != nil {
		return nil, err
	}
	body, err := p.Objects.Open(ctx, kept.Object)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	return io.ReadAll(body)
}

// published is the registry's.
func (p *Packages) published(ctx context.Context, m config.Module) ([]byte, error) {
	switch {
	case p.Registry == nil:
		return nil, errors.New("this node has no copy of its package yet")
	case m.Source == "" && p.Rows == nil:
		return nil, errors.New("it was added as a file, and only the company's running nodes hold it")
	case m.Source == "":
		return nil, errors.New("the company keeps no copy of its package, and it was added as a file; add the file again")
	}
	r, err := registry.ParseReference(m.Source)
	if err != nil {
		return nil, err
	}
	return p.Registry.Fetch(ctx, r, m.Digest)
}

// ---- the node's own folder ------------------------------------------------ //

// suffix ends every package's file name, so nothing else in the folder is ever
// taken for one, or swept.
const suffix = ".module"

func (p *Packages) path(hash objstore.Hash) string {
	return filepath.Join(p.Dir, string(hash)+suffix)
}

// local is the node's own copy, and nil for none. One that no longer holds what
// its name says is as good as none.
func (p *Packages) local(ctx context.Context, hash objstore.Hash) []byte {
	if p.Dir == "" {
		return nil
	}
	archive, err := os.ReadFile(p.path(hash))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err == nil && objstore.HashOf(archive) != hash:
		err = errors.New("its bytes are not the ones it is named by")
	}
	if err != nil {
		p.Log.WarnContext(ctx, "module_copy_unreadable", "path", p.path(hash), "error", err,
			"detail", "the package is read from the company's object store instead")
		return nil
	}
	return archive
}

// write saves the node's own copy. FAILING IS NOT A FAILURE TO GET: the package
// is in hand, and the next get reads it from where this one did.
func (p *Packages) write(ctx context.Context, hash objstore.Hash, archive []byte) {
	if p.Dir == "" {
		return
	}
	if err := p.save(hash, archive); err != nil {
		p.Log.WarnContext(ctx, "module_copy_not_saved", "path", p.path(hash), "error", err,
			"detail", "this node reads the package from the company's object store each time it starts")
	}
}

// save writes the copy under another name and moves it into place, so a node
// stopped half way leaves no short file under a package's own.
func (p *Packages) save(hash objstore.Hash, archive []byte) (err error) {
	if err = os.MkdirAll(p.Dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(p.Dir, "arriving-*"+suffix)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	_, err = f.Write(archive)
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), p.path(hash))
}

// Sweep removes the node's own copy of every package not in use that was
// written before cutoff, and reports how many went. The company's copies are
// not its to remove.
func (p *Packages) Sweep(inUse map[string]config.Module, cutoff time.Time) (int64, error) {
	entries, err := os.ReadDir(p.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("list this node's module packages: %w", err)
	}
	used := map[string]bool{}
	for _, m := range inUse {
		if hash, err := hashOf(m.Digest); err == nil {
			used[string(hash)+suffix] = true
		}
	}
	var swept int64
	var failed []error
	for _, e := range entries {
		if used[e.Name()] || !strings.HasSuffix(e.Name(), suffix) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(p.Dir, e.Name())); err != nil {
			failed = append(failed, err)
			continue
		}
		swept++
	}
	return swept, errors.Join(failed...)
}

// hashOf is the hash a digest names, which is also a safe file name.
func hashOf(digest string) (objstore.Hash, error) {
	hex, ok := strings.CutPrefix(digest, "sha256:")
	hash := objstore.Hash(hex)
	if !ok || !hash.Valid() {
		return "", fmt.Errorf("the digest %.80q must be sha256: and 64 hex digits", digest)
	}
	return hash, nil
}
