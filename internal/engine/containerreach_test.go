package engine_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A LINUX HOST WHOSE API BINDS LOOPBACK CANNOT BE REACHED FROM ITS CONTAINER
// BOXES, AND SAYS SO: the advisory names the field to change, api.public, which
// serves the boxes on their network, and each variable a box dials, and stays
// quiet wherever the bind answers or is not the one a box dials: another OS, a
// wider bind, a public listener boxes dial instead, a node without ingress or
// starting no container box, a company with no container cell. A Gitlet node
// running checks in containers warns too; a seats node whose seats run direct,
// or a Gitlet node whose checks run as pods, does not.
//
// Mutation: drop the checks arm, and the Gitlet node is quiet; judge the seats
// arm on every cell, or the checks arm on any company running checks, and a
// quiet node warns; leave a variable out of the advisory: red.
func TestALoopbackBindOnLinuxWarnsAContainerCompany(t *testing.T) {
	t.Parallel()
	container := sandboxCompany(t, "container")
	direct := sandboxCompany(t, "direct")
	checks := checksCompany(t)
	kubeChecks := kubeChecksCompany(t)
	for _, tc := range []struct {
		name     string
		api      config.API
		roles    []string
		goos     string
		cfg      *config.Company
		wantPath string
	}{
		{"loopback on linux", config.API{Host: "127.0.0.1", Port: 8000}, nil, "linux", container, "api.host"},
		{"localhost on linux", config.API{Host: "localhost", Port: 8000}, nil, "linux", container, "api.host"},
		{"the IPv6 loopback on linux", config.API{Host: "::1", Port: 8000}, nil, "linux", container, "api.host"},
		{"a loopback public listener", config.API{Host: "0.0.0.0", Port: 8000,
			Public: config.APIPublic{Host: "127.0.0.1", Port: 8080}}, nil, "linux", container, "api.public.host"},
		{"loopback on macOS, where the runtime forwards it", config.API{Host: "127.0.0.1", Port: 8000}, nil, "darwin", container, ""},
		{"every interface", config.API{Host: "", Port: 8000}, nil, "linux", container, ""},
		{"the bridge address", config.API{Host: "172.17.0.1", Port: 8000}, nil, "linux", container, ""},
		{"a public listener on every interface", config.API{Host: "127.0.0.1", Port: 8000,
			Public: config.APIPublic{Port: 8080}}, nil, "linux", container, ""},
		{"no listener at all", config.API{Host: "127.0.0.1"}, nil, "linux", container, ""},
		{"a node without the ingress role, which serves its probes alone",
			config.API{Host: "127.0.0.1", Port: 8000}, []string{"data", "seats"}, "linux", container, ""},
		{"an ingress node that runs no seats, so starts no box on its host",
			config.API{Host: "127.0.0.1", Port: 8000}, []string{"data", "ingress"}, "linux", container, ""},
		{"a node with the ingress role among others", config.API{Host: "127.0.0.1", Port: 8000},
			[]string{"data", "ingress", "seats"}, "linux", container, "api.host"},
		{"no container cell", config.API{Host: "127.0.0.1", Port: 8000}, nil, "linux", direct, ""},
		{"a Gitlet node whose checks run in containers, running no seats",
			config.API{Host: "127.0.0.1", Port: 8000}, []string{"data", "gitlet", "ingress"}, "linux", checks,
			"api.host"},
		{"a seats node of a company whose seats run direct and whose checks run in containers",
			config.API{Host: "127.0.0.1", Port: 8000}, []string{"data", "ingress", "seats"}, "linux", checks, ""},
		{"a Gitlet node of a company running no checks, running no seats",
			config.API{Host: "127.0.0.1", Port: 8000}, []string{"data", "gitlet", "ingress"}, "linux", container, ""},
		{"a Gitlet node whose checks run in the kubernetes cell, running no seats",
			config.API{Host: "127.0.0.1", Port: 8000}, []string{"data", "gitlet", "ingress"}, "linux", kubeChecks, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			boot := &config.Bootstrap{API: tc.api, Node: config.Node{Roles: tc.roles}}
			got := engine.ContainerReachWarnings(boot, tc.cfg, tc.goos)
			if tc.wantPath == "" {
				if len(got) != 0 {
					t.Fatalf("warned %+v where no container box is cut off by this bind", got)
				}
				return
			}
			if len(got) != 1 || got[0].Path != tc.wantPath {
				t.Fatalf("warnings = %+v, want one at %s", got, tc.wantPath)
			}
			for _, remedy := range []string{"bind api.public.host", "keep api.host on loopback",
				mcpbridge.BaseURLVar, sandbox.OtelReceiverURLVar, sandbox.BoxGitURLVar} {
				if !strings.Contains(got[0].Message, remedy) {
					t.Errorf("the advisory does not name its remedy, %q: %s", remedy, got[0].Message)
				}
			}
		})
	}
}

// sandboxCompany is a minimal company whose one engineer's code work runs in cell.
func sandboxCompany(t *testing.T, cell string) *config.Company {
	t.Helper()
	doc := `
name: Acme
providers:
  llm:
    default: {model: sonnet}
  sandbox:
    local: {` + map[bool]string{true: "image: example.com/coding:1", false: ""}[cell == "container"] + `}
    default_run_in: ` + cell + `
roles:
  - name: Engineer
    handle: eng
    goal: build
`
	cfg, err := config.ParseCompanyDocument([]byte(doc))
	if err == nil {
		err = cfg.Validate()
	}
	if err != nil {
		t.Fatalf("company: %v", err)
	}
	return cfg
}

// checksCompany is a minimal company hosting its code on Gitlet, whose checks
// run in containers made from its image while its one engineer's code work
// runs `direct`.
func checksCompany(t *testing.T) *config.Company {
	t.Helper()
	cfg, err := config.ParseCompanyDocument([]byte(`
name: Acme
providers:
  llm:
    default: {model: sonnet}
  sandbox:
    local: {image: example.com/checks:1}
    default_run_in: direct
code:
  backend: gitlet
roles:
  - name: Engineer
    handle: eng
    goal: build
`))
	if err == nil {
		err = cfg.Validate()
	}
	if err != nil {
		t.Fatalf("company: %v", err)
	}
	if refusal := cfg.ChecksRefusal(); refusal != "" {
		t.Fatalf("the premise: the company runs checks, not %q", refusal)
	}
	return cfg
}

// kubeChecksCompany is a minimal company hosting its code on Gitlet whose seats
// and checks all run as pods in the kubernetes cell.
func kubeChecksCompany(t *testing.T) *config.Company {
	t.Helper()
	cfg, err := config.ParseCompanyDocument([]byte(`
name: Acme
providers:
  llm:
    default: {model: sonnet, auth: {mode: api-key, api_key: "${ANTHROPIC_API_KEY}"}}
  sandbox:
    kubernetes:
      namespace: acme-box
      image: registry.example/box@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
      runtime_class: gvisor
      default_size: {cpu_millicores: 500, memory_mib: 1024}
      ceiling: {cpu_millicores: 2000, memory_mib: 4096}
      max_run_seconds: 21600
    default_run_in: kubernetes
code:
  backend: gitlet
roles:
  - name: Engineer
    handle: eng
    goal: build
`))
	if err == nil {
		err = cfg.Validate()
	}
	if err != nil {
		t.Fatalf("company: %v", err)
	}
	if cell := cfg.ChecksCell(); cell != config.PlacementKubernetes {
		t.Fatalf("the premise: the company's checks run in the kubernetes cell, not %q", cell)
	}
	return cfg
}
