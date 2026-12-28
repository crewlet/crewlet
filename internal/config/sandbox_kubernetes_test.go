package config

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// seatCompany is a company whose one seat runs its executor on entry, with
// the catalogue sandbox.
func seatCompany(sandbox, entry string) string {
	return "name: Acme\nproviders:\n  sandbox:\n" + sandbox + "  llm:\n    main: " + entry +
		"\nroles:\n  - name: SWE\n    llm: main\n"
}

const (
	kubeImage = "registry.example/box@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	kubeBlock = "    kubernetes:\n      namespace: acme-box\n      image: " + kubeImage + "\n" +
		"      runtime_class: gvisor\n      node_selector: {pool: boxes}\n" +
		"      tolerations: [{key: boxes, operator: Exists, effect: NoSchedule}]\n" +
		"      default_size: {cpu_millicores: 500, memory_mib: 1024}\n" +
		"      ceiling: {cpu_millicores: 2000, memory_mib: 4096}\n      max_run_seconds: 3600\n"
	keyedKube = "{model: sonnet, run_in: kubernetes, auth: {mode: api-key, api_key: \"${ANTHROPIC_API_KEY}\"}}"
)

// A KUBERNETES CATALOGUE RUNS a seat whose entry signs in with a key, and
// serves the kubernetes cell alone.
func TestAKubernetesCatalogueRunsAKeyedEntry(t *testing.T) {
	t.Parallel()
	c, err := ParseCompany([]byte(seatCompany(kubeBlock, keyedKube)))
	if err != nil {
		t.Fatalf("refused:\n%v", err)
	}
	if cells := c.Providers.Sandbox.Cells(); !slices.Equal(cells, []Placement{PlacementKubernetes}) {
		t.Errorf("Cells = %v, want the kubernetes cell alone", cells)
	}
	if _, reached := c.SandboxPlacements()[PlacementKubernetes]; !reached {
		t.Error("the kubernetes cell is not reached, so no backend would be built for it")
	}
}

// THE BLOCK NAMES WHAT THE API SERVER AND A REVIEWED IMAGE ACCEPT: a namespace
// that is a DNS label, an image pinned by digest, a runtime class, node labels
// and tolerations as the API server spells them, a default size within its
// ceiling and a hard time limit. Each refused at its own line.
//
// Mutation: accept a tag, a default above the ceiling, or a node selector the
// API server would refuse, and this fails.
func TestAKubernetesBlockIsHeldToWhatTheClusterAccepts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, from, to, path, says string }{
		{"a namespace that is no DNS label", "acme-box", "Acme_Box", "providers.sandbox.kubernetes.namespace", "DNS label"},
		{"an image by tag", kubeImage, "registry.example/box:latest", "providers.sandbox.kubernetes.image", "digest"},
		{"no runtime class", "runtime_class: gvisor", "runtime_class: \"\"", "providers.sandbox.kubernetes.runtime_class",
			"sandboxed runtime"},
		{"a default above its ceiling", "default_size: {cpu_millicores: 500", "default_size: {cpu_millicores: 3000",
			"providers.sandbox.kubernetes.default_size", "above its ceiling"},
		{"too little memory", "memory_mib: 1024", "memory_mib: 64", "providers.sandbox.kubernetes.default_size.memory_mib",
			"at least"},
		{"a short hard limit", "max_run_seconds: 3600", "max_run_seconds: 60",
			"providers.sandbox.kubernetes.max_run_seconds", "600"},
		{"a node selector key that is no label key", "node_selector: {pool: boxes}",
			"node_selector: {\"-pool\": boxes}", "providers.sandbox.kubernetes.node_selector.-pool", "label key"},
		{"a node selector value that is no label value", "node_selector: {pool: boxes}",
			"node_selector: {pool: \"box pool\"}", "providers.sandbox.kubernetes.node_selector.pool", "label value"},
		{"a toleration key that is no label key", "key: boxes,", "key: \"boxes/\",",
			"providers.sandbox.kubernetes.tolerations[0].key", "label key"},
		{"a toleration naming a value it ignores", "operator: Exists,", "operator: Exists, value: x,",
			"providers.sandbox.kubernetes.tolerations[0].value", "takes none"},
		{"a storage class that is no name", "max_run_seconds: 3600",
			"max_run_seconds: 3600\n      storage_class: Fast_SSD", "providers.sandbox.kubernetes.storage_class",
			"StorageClass"},
		{"a home size with no class to make it in", "max_run_seconds: 3600",
			"max_run_seconds: 3600\n      home_bytes: 10737418240", "providers.sandbox.kubernetes.home_bytes",
			"storage_class"},
		{"a home below a checkout", "max_run_seconds: 3600",
			"max_run_seconds: 3600\n      storage_class: fast\n      home_bytes: 1048576",
			"providers.sandbox.kubernetes.home_bytes", "outside"},
		{"a home past a unit mistake", "max_run_seconds: 3600",
			"max_run_seconds: 3600\n      storage_class: fast\n      home_bytes: 2199023255552",
			"providers.sandbox.kubernetes.home_bytes", "outside"},
		{"finalizers, which no box pod carries", "max_run_seconds: 3600",
			"max_run_seconds: 3600\n      finalizers: [meter.example.com/usage]",
			"providers.sandbox.kubernetes.finalizers", "finalizers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			block := strings.Replace(kubeBlock, tc.from, tc.to, 1)
			err := rejects(t, seatCompany(block, keyedKube), tc.path)
			if !strings.Contains(err.Error(), tc.says) {
				t.Errorf("the refusal does not say %q:\n%v", tc.says, err)
			}
		})
	}
}

// A KEPT HOME'S CLAIM IS 10 GIB UNLESS home_bytes SAYS OTHERWISE, and only
// a block naming its storage class keeps one.
//
// Mutation: default the size to anything else, or read home_bytes past it,
// and this fails.
func TestAKeptHomesClaimIsSizedByItsBlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, extra string
		class       string
		want        int64
	}{
		{"no class", "", "", DefaultKubeHomeBytes},
		{"a class, its default size", "      storage_class: fast\n", "fast", 10 << 30},
		{"a class and its size", "      storage_class: fast\n      home_bytes: 21474836480\n", "fast", 20 << 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, err := ParseCompany([]byte(seatCompany(kubeBlock+tc.extra, keyedKube)))
			if err != nil {
				t.Fatalf("refused:\n%v", err)
			}
			k := c.Providers.Sandbox.Kubernetes
			if k.StorageClass != tc.class || k.HomeSize() != tc.want {
				t.Errorf("class %q, home %d; want %q, %d", k.StorageClass, k.HomeSize(), tc.class, tc.want)
			}
		})
	}
}

// EACH REACHED CELL NEEDS THE BLOCK THAT SERVES IT, and the double replaces
// every block. Mutation: drop the backend check, and a kubernetes entry on a
// local catalogue validates and fails every launch.
func TestEachReachedCellNeedsTheBlockThatServesIt(t *testing.T) {
	t.Parallel()
	local := "    local: {}\n    default_run_in: direct\n"
	err := rejects(t, seatCompany(local, keyedKube), "providers.sandbox.kubernetes")
	if !errors.Is(err, ErrMissing) ||
		!strings.Contains(err.Error(), "providers.llm.main.run_in runs in the kubernetes cell") {
		t.Errorf("a kubernetes entry on a local catalogue = %v, want the kubernetes block missing, naming the entry", err)
	}

	err = rejects(t, seatCompany(kubeBlock, "{model: sonnet, run_in: direct}"), "providers.sandbox.local")
	if !errors.Is(err, ErrMissing) {
		t.Errorf("a direct entry on a kubernetes catalogue = %v, want the local block missing", err)
	}

	err = rejects(t, "name: Acme\nproviders:\n  sandbox:\n    fake: true\n"+kubeBlock+
		"  llm:\n    main: {model: sonnet}\nroles:\n  - name: SWE\n    llm: main\n", "providers.sandbox.fake")
	if !errors.Is(err, ErrConflict) {
		t.Errorf("the double beside a kubernetes block = %v, want a conflict", err)
	}
}

// A LOGIN THIS HOST KEEPS NEVER REACHES A KUBERNETES BOX, and a kubernetes
// block no run reaches configures nothing. Mutation: drop the off-host
// sign-in rule, and a subscription entry validates and every launch is refused.
func TestAKubernetesEntryMaySignInOnlyWithAKeyAndItsBlockMustBeReached(t *testing.T) {
	t.Parallel()
	err := rejects(t, seatCompany(kubeBlock, "{model: sonnet, run_in: kubernetes}"), "providers.llm.main.auth.mode")
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "runs in the kubernetes cell") {
		t.Errorf("a subscription entry in the kubernetes cell = %v, want a conflict naming the cell", err)
	}
	local := "    local:\n      state_dir: /var/lib/crewlet\n"
	err = rejects(t, seatCompany(local+kubeBlock, "{model: sonnet, run_in: direct}"), "providers.sandbox.kubernetes")
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "no executor or answer of Ask Crewlet's runs in the kubernetes cell") {
		t.Errorf("a kubernetes block nothing reaches = %v, want a conflict saying so", err)
	}
}
