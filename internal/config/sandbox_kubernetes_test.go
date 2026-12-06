package config

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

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
	c, err := ParseCompany([]byte(remoteCompany(kubeBlock, keyedKube)))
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
// that is a DNS label, an image pinned by digest, a runtime class, a default
// size within its ceiling and a hard time limit. Each refused at its own line.
//
// Mutation: accept a tag, or a default above the ceiling, and this fails.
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
		{"a toleration naming a value it ignores", "operator: Exists,", "operator: Exists, value: x,",
			"providers.sandbox.kubernetes.tolerations[0].value", "takes none"},
		{"a finalizer with no prefix", "max_run_seconds: 3600", "max_run_seconds: 3600\n      finalizers: [usage]",
			"providers.sandbox.kubernetes.finalizers[0]", "not a finalizer"},
		{"a finalizer named twice", "max_run_seconds: 3600",
			"max_run_seconds: 3600\n      finalizers: [meter.example.com/usage, meter.example.com/usage]",
			"providers.sandbox.kubernetes.finalizers[1]", "named twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			block := strings.Replace(kubeBlock, tc.from, tc.to, 1)
			err := rejects(t, remoteCompany(block, keyedKube), tc.path)
			if !strings.Contains(err.Error(), tc.says) {
				t.Errorf("the refusal does not say %q:\n%v", tc.says, err)
			}
		})
	}
}

// A LOGIN THIS HOST KEEPS NEVER REACHES A KUBERNETES BOX, and a kubernetes
// block no run reaches configures nothing. Mutation: hold only the remote cell
// to keys, and a subscription entry validates and every launch is refused.
func TestAKubernetesEntryMaySignInOnlyWithAKeyAndItsBlockMustBeReached(t *testing.T) {
	t.Parallel()
	err := rejects(t, remoteCompany(kubeBlock, "{model: sonnet, run_in: kubernetes}"), "providers.llm.main.auth.mode")
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "runs in the kubernetes cell") {
		t.Errorf("a subscription entry in the kubernetes cell = %v, want a conflict naming the cell", err)
	}
	local := "    local:\n      state_dir: /var/lib/crewlet\n"
	err = rejects(t, remoteCompany(local+kubeBlock, "{model: sonnet, run_in: direct}"), "providers.sandbox.kubernetes")
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "no executor runs in the kubernetes cell") {
		t.Errorf("a kubernetes block nothing reaches = %v, want a conflict saying so", err)
	}
}
