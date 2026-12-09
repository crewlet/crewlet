package config

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/vaultkeyring"
)

// SecretsVault keeps the keyring as HashiCorp Vault transit ciphertext: each
// entry of `secrets.keys` wrapped under one transit key, read from WrappedDir
// and unwrapped into memory at start ([Secrets.OpenFromVault], internal/vaultkeyring),
// so no file on the node's host holds key material.
type SecretsVault struct {
	// Address is Vault's base URL.
	Address string `yaml:"address" json:"address" js:"required;maxlen=2048" desc:"Vault's address, such as https://vault.example.com:8200. https, or plain http only to a loopback address or localhost: the answers carry the keys."`

	// CAFile verifies Vault's certificate.
	CAFile string `yaml:"ca_file,omitempty" json:"ca_file,omitempty" desc:"A PEM bundle Vault's certificate is verified against. Empty trusts the system's roots."`

	// AuthMount is the auth method's mount path, without auth/.
	AuthMount string `yaml:"auth_mount" json:"auth_mount" js:"required;maxlen=255;pattern=^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$" desc:"The JWT or Kubernetes auth mount the engine logs in at, without auth/ (kubernetes logs in at auth/kubernetes/login)."`

	// Role is the role the engine logs in as.
	Role string `yaml:"role" json:"role" js:"required;maxlen=255" desc:"The auth role the engine logs in as. Its policy needs update on <transit_mount>/decrypt/<transit_key> and nothing else."`

	// TokenFile is the token presented at login.
	TokenFile string `yaml:"token_file" json:"token_file" js:"required" desc:"A file holding the service account token the engine logs in with, such as a projected token with audience vault. Read once, at start."`

	// TransitMount is the transit engine's path; empty is transit.
	TransitMount string `yaml:"transit_mount,omitempty" json:"transit_mount,omitempty" js:"maxlen=255;pattern=^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$" desc:"The transit secrets engine's mount path. Empty is transit."`

	// TransitKey wraps every entry.
	TransitKey string `yaml:"transit_key" json:"transit_key" js:"required;maxlen=255;pattern=^[A-Za-z0-9._-]+$" desc:"The transit key every keyring entry is wrapped under."`

	// WrappedDir holds one file per key id, its ciphertext.
	WrappedDir string `yaml:"wrapped_dir" json:"wrapped_dir" js:"required" desc:"A directory holding one file per keyring entry, named by its key id and holding its transit ciphertext (vault:v1:...), as a mounted Kubernetes Secret lays it out."`

	// HandoffFile is where a Vault token is handed over for one start.
	HandoffFile string `yaml:"handoff_file,omitempty" json:"handoff_file,omitempty" desc:"Set, the engine does not log in itself: it takes the Vault token crewlet secrets vault-login left in this file (an init container holding token_file), removes the file before asking Vault anything, and fails a start that finds none. Its directory must be writable by the engine. Empty, the engine logs in with token_file."`
}

// defaultTransitMount is Vault's own default path for the transit engine.
const defaultTransitMount = "transit"

// MaxVaultNameBytes bounds the role, the transit key and each mount path:
// far past any name a person writes, so a longer one is a template gone wrong,
// refused here rather than sent to Vault in a request line.
const MaxVaultNameBytes = 255

// vaultPathPattern is a mount path: segments of letters, digits, '.', '_' and
// '-'. [vaultPath] also refuses a `.` or `..` segment, so a path built from it
// names that mount and nothing beside it.
var vaultPathPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

func vaultPath(path string) bool {
	return vaultPathPattern.MatchString(path) &&
		!slices.ContainsFunc(strings.Split(path, "/"), func(seg string) bool { return seg == "." || seg == ".." })
}

func (v *SecretsVault) validate(path Path) error {
	var p problems
	if problem := vaultAddressProblem(v.Address); problem != "" {
		p.add(at(path, "address"), ErrShape, "%s", problem)
	}
	switch {
	case v.AuthMount == "":
		p.add(at(path, "auth_mount"), ErrMissing, "required: the auth mount the engine logs in at")
	case strings.HasPrefix(v.AuthMount, "auth/"):
		p.add(at(path, "auth_mount"), ErrShape, "%q starts with auth/, which the login adds itself: write %q",
			v.AuthMount, strings.TrimPrefix(v.AuthMount, "auth/"))
	case !vaultPath(v.AuthMount):
		p.add(at(path, "auth_mount"), ErrShape, "%q is not a mount path: segments of letters, digits, '.', '_' and '-'", v.AuthMount)
	}
	if v.Role == "" {
		p.add(at(path, "role"), ErrMissing, "required: the role the engine logs in as")
	}
	if v.TokenFile == "" {
		p.add(at(path, "token_file"), ErrMissing, "required: the file holding the token the engine logs in with")
	}
	if v.TransitMount != "" && !vaultPath(v.TransitMount) {
		p.add(at(path, "transit_mount"), ErrShape, "%q is not a mount path: segments of letters, digits, '.', '_' and '-'", v.TransitMount)
	}
	switch {
	case v.TransitKey == "":
		p.add(at(path, "transit_key"), ErrMissing, "required: the transit key every entry is wrapped under")
	case !secretKeyIDPattern.MatchString(v.TransitKey) || v.TransitKey == "." || v.TransitKey == "..":
		p.add(at(path, "transit_key"), ErrShape, "%q must contain only letters, digits, '.', '_' or '-'", v.TransitKey)
	}
	if v.WrappedDir == "" {
		p.add(at(path, "wrapped_dir"), ErrMissing, "required: the directory holding the wrapped entries")
	}
	for _, f := range []struct{ name, value string }{
		{"auth_mount", v.AuthMount}, {"role", v.Role}, {"transit_mount", v.TransitMount}, {"transit_key", v.TransitKey},
	} {
		if len(f.value) > MaxVaultNameBytes {
			p.add(at(path, f.name), ErrOutOfRange, "is %d bytes, and at most %d are allowed", len(f.value), MaxVaultNameBytes)
		}
	}
	return p.err()
}

// vaultAddressProblem says what is wrong with address, or "". Plain http is
// refused but to a literal loopback address or localhost: Vault's answers
// carry the keyring in the clear.
func vaultAddressProblem(address string) string {
	if address == "" {
		return "required: Vault's address"
	}
	u, err := url.Parse(address)
	switch {
	case err != nil || u.Host == "":
		return "is not an absolute URL"
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return "carries credentials, a query or a fragment: give the base URL alone"
	case u.Scheme == "https":
		return ""
	case u.Scheme == "http" && vaultkeyring.PlainHTTPAllowed(u.Hostname()):
		return ""
	case u.Scheme == "http":
		return "is plain http to a host that is not a loopback address or localhost, and Vault's answers " +
			"carry the keyring in the clear: use https"
	default:
		return "must be an https URL"
	}
}

// OpenFromVault opens a keyring kept in Vault (secrets.vault): it reads the wrapped
// entries, logs in (or takes the token handed over in handoff_file), decrypts
// each and puts them in Keys, leaving the keyring in the shape a file-held one
// has. A keyring held in the file is left alone.
//
// Once per process: a command that loads Tier A again for the same entries
// (`crewlet run` reads its store before the engine starts) takes the keys this
// process already opened, so a start logs in to Vault once.
//
// It fails closed: a keyring that does not open is a node that does not start,
// with the error naming the role, mount and entry, never a key or ciphertext.
func (s *Secrets) OpenFromVault(ctx context.Context) error {
	if s.Vault == nil {
		return nil
	}
	v := s.Vault
	wrapped, err := vaultkeyring.ReadWrapped(v.WrappedDir)
	if err != nil {
		return fmt.Errorf("secrets.vault.wrapped_dir: %w", err)
	}
	if _, ok := wrapped[s.ActiveKeyID]; !ok {
		return fault(field("secrets.active_key_id"), ErrUnknownValue,
			"%q matches no wrapped entry in %s (it holds %s)", s.ActiveKeyID, v.WrappedDir,
			strings.Join(slices.Sorted(maps.Keys(wrapped)), ", "))
	}
	source := v.sourceDigest(wrapped)
	if keys, ok := unwrapped.get(source); ok {
		s.Keys, s.Vault = keys, nil
		return s.validate(field("secrets"))
	}
	plain, err := vaultkeyring.Unwrap(ctx, v.source(), wrapped)
	if err != nil {
		return fmt.Errorf("secrets.vault: %w", err)
	}
	keys := make([]SecretKey, 0, len(plain))
	for _, id := range slices.Sorted(maps.Keys(plain)) {
		// Vault returns base64 of whatever was wrapped: anything but 32
		// bytes is a data key of another size, refused as a file's would be.
		if _, err := secrets.DecodeKey(plain[id]); err != nil {
			return fault(field("secrets.vault"), ErrShape,
				"entry %q: %v; wrap a 256-bit data key (datakey/wrapped with bits 256)", id, err)
		}
		keys = append(keys, SecretKey{ID: id, Material: strings.TrimSpace(plain[id])})
	}
	unwrapped.put(source, keys)
	s.Keys, s.Vault = slices.Clone(keys), nil
	return s.validate(field("secrets"))
}

// HandOffVaultToken logs in as the keyring's role with token_file and leaves
// the token in handoff_file for the engine's next start (`crewlet secrets
// vault-login`), returning its lease; it needs a Vault keyring with that file.
func (s *Secrets) HandOffVaultToken(ctx context.Context) (time.Duration, error) {
	switch {
	case s.Vault == nil:
		return 0, fault(field("secrets.vault"), ErrMissing, "the keyring is not kept in Vault, so there is no token to hand over")
	case s.Vault.HandoffFile == "":
		return 0, fault(field("secrets.vault.handoff_file"), ErrMissing,
			"required to hand a token over: the engine logs in with token_file itself without one")
	}
	lease, err := vaultkeyring.Handoff(ctx, s.Vault.source())
	if err != nil {
		return 0, fmt.Errorf("secrets.vault: %w", err)
	}
	return lease, nil
}

// ErrKeyringDiffers is a keyring kept in Vault that does not hold exactly the
// keys of the keyring it is to replace ([Secrets.CheckVaultAgainst]).
var ErrKeyringDiffers = errors.New("the keyring kept in Vault differs from the one it replaces")

// CheckVaultAgainst opens the keyring s keeps in Vault with a login of its own
// (leaving a handed-over token for the engine) and requires held's ids, active
// key and keys, returning how many matched or ErrKeyringDiffers naming ids.
func (s *Secrets) CheckVaultAgainst(ctx context.Context, held *Secrets) (int, error) {
	switch {
	case s.Vault == nil:
		return 0, fault(field("secrets.vault"), ErrMissing, "the keyring to check is not kept in Vault")
	case held.Vault != nil || len(held.Keys) == 0:
		return 0, fault(field("secrets.keys"), ErrMissing, "the keyring to check against holds no keys in the file")
	}
	v := *s.Vault
	v.HandoffFile = ""
	probe := Secrets{ActiveKeyID: s.ActiveKeyID, Vault: &v}
	if err := probe.OpenFromVault(ctx); err != nil {
		return 0, err
	}
	opened, err := probe.Keyring()
	if err != nil {
		return 0, err
	}
	want, err := held.Keyring()
	if err != nil {
		return 0, err
	}
	var differs []string
	if opened.ActiveID != want.ActiveID {
		differs = append(differs, fmt.Sprintf("its active key is %q, and the one it replaces seals under %q",
			opened.ActiveID, want.ActiveID))
	}
	for _, id := range slices.Sorted(maps.Keys(want.Keys)) {
		key, ok := opened.Keys[id]
		switch {
		case !ok:
			differs = append(differs, fmt.Sprintf("it has no entry %q", id))
		case subtle.ConstantTimeCompare(key, want.Keys[id]) != 1:
			differs = append(differs, fmt.Sprintf("entry %q unwraps to another key than the one it replaces", id))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(opened.Keys)) {
		if _, ok := want.Keys[id]; !ok {
			differs = append(differs, fmt.Sprintf("its entry %q is no key of the one it replaces", id))
		}
	}
	if len(differs) > 0 {
		return 0, fmt.Errorf("%w: %s", ErrKeyringDiffers, strings.Join(differs, "; "))
	}
	return len(want.Keys), nil
}

// source is where the keyring opens, for internal/vaultkeyring.
func (v *SecretsVault) source() vaultkeyring.Source {
	return vaultkeyring.Source{
		Address: v.Address, CAFile: v.CAFile, AuthMount: v.AuthMount, Role: v.Role, TokenFile: v.TokenFile,
		TransitMount: v.TransitMountOrDefault(), TransitKey: v.TransitKey, HandoffFile: v.HandoffFile,
	}
}

// unwrapped is every keyring this process opened from Vault, by
// [SecretsVault.sourceDigest]: the keys stay in the process's memory either
// way, for as long as the engine runs.
var unwrapped = &unwrappedKeyrings{byDigest: map[[sha256.Size]byte][]SecretKey{}}

type unwrappedKeyrings struct {
	mu       sync.Mutex
	byDigest map[[sha256.Size]byte][]SecretKey
}

func (u *unwrappedKeyrings) get(digest [sha256.Size]byte) ([]SecretKey, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	keys, ok := u.byDigest[digest]
	return slices.Clone(keys), ok
}

func (u *unwrappedKeyrings) put(digest [sha256.Size]byte, keys []SecretKey) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.byDigest[digest] = slices.Clone(keys)
}

// sourceDigest names a keyring by where it opens and what is wrapped: the
// same entries at the same Vault, key and role are the same keyring.
func (v *SecretsVault) sourceDigest(wrapped map[string]string) [sha256.Size]byte {
	h := sha256.New()
	for _, part := range []string{v.Address, v.CAFile, v.AuthMount, v.Role, v.TransitMountOrDefault(), v.TransitKey} {
		_, _ = fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	for _, id := range slices.Sorted(maps.Keys(wrapped)) {
		_, _ = fmt.Fprintf(h, "%d:%s%d:%s", len(id), id, len(wrapped[id]), wrapped[id])
	}
	var out [sha256.Size]byte
	h.Sum(out[:0])
	return out
}

// TransitMountOrDefault is the transit engine's path, transit when unset.
func (v *SecretsVault) TransitMountOrDefault() string {
	if v.TransitMount == "" {
		return defaultTransitMount
	}
	return v.TransitMount
}
