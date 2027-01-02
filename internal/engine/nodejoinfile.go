package engine

import (
	"errors"
	"fmt"
	"os"
	"path"
	"slices"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// A MACHINE THAT JOINS IS GIVEN THE FILE OF A NODE THAT RUNS AGENTS AND NOTHING ELSE, made of what the node that answers it goes by:
// how to get in, the company's keys, and what every node is to have alike ([config.FleetWide]). The settings of another role are left
// out, and so is what the fleet has one value of, since a file that says nothing of it asks for no other (ADR-3988).

// settingsHead is what whoever opens the file reads first.
const settingsHead = `# What Crewlet goes by on this server, as the company gave it when the server joined.
# THE COMPANY'S KEYS ARE IN HERE: only the user that runs Crewlet may read it.
`

// ErrJoinKeysInVault is that no file of a node may hold the keys ([config.Secrets.FromVault]), so that none can be made for another.
var ErrJoinKeysInVault = errors.New("engine: the company keeps its keys in Vault, so a server that joins can't be given them")

// NoJoinSettings is that what this node goes by makes no file that another machine could start with, and why.
type NoJoinSettings struct{ Why error }

func (e *NoJoinSettings) Error() string {
	return "engine: no settings can be made for a server that joins: " + e.Why.Error()
}

func (e *NoJoinSettings) Unwrap() error { return e.Why }

// settingsFor is what makes the machine that wants it the node called id, in a fleet whose nodes go by of.
func settingsFor(id string, of *config.Bootstrap, want nodejoin.Wants) (nodejoin.Settings, error) {
	if of.Secrets.FromVault() {
		return nodejoin.Settings{}, ErrJoinKeysInVault
	}
	file := config.Bootstrap{
		Node:         config.Node{ID: id, Roles: []string{string(placement.RoleSeats)}},
		Store:        config.Store{Path: path.Join(want.Dir, "node.db"), Scratch: true},
		Coordination: of.Coordination,
		Secrets:      config.Secrets{ActiveKeyID: of.Secrets.ActiveKeyID, Keys: of.Secrets.Keys},
		Artifacts:    config.Artifacts{Limits: of.Artifacts.Limits},
		// Of its own address only the machine itself has any use: for whether it is well, and for the tools of its agents. THE
		// OTHERS ARE THE COMPANY'S, to build links on, and no node without the ingress role opens their ports.
		API: config.API{Host: "127.0.0.1", Port: want.Port, ExternalURL: of.API.ExternalURL,
			Public:    config.APIPublic{Port: of.API.Public.Port, ExternalURL: of.API.Public.ExternalURL},
			Artifacts: config.APIArtifacts{Port: of.API.Artifacts.Port, ExternalURL: of.API.Artifacts.ExternalURL}},
	}
	if files := of.Store.Objects; files.BackendOrDefault() == config.ObjectBackendS3 {
		// A node whose file names another store than the fleet's refuses to start, unless the fleet was told of one.
		file.Store.Objects = config.StoreObjects{Backend: files.Backend, S3: files.S3}
	}
	var beside map[string][]byte
	var err error
	if of.BrokerKind() == placement.BrokerClient {
		file.Stream, beside, err = dialsAs(of.Stream, want.Dir)
	} else {
		file.Stream.Leaf.URLs = []string{want.Address}
	}
	if err != nil {
		return nodejoin.Settings{}, &NoJoinSettings{Why: err}
	}
	text, err := config.EncodeBootstrapYAML(&file)
	if err != nil {
		return nodejoin.Settings{}, &NoJoinSettings{Why: err}
	}
	if named := envref.Names(string(text)); len(named) > 0 {
		// This node's own variables have been put in already, so the machine would look for one that a value happens to spell.
		return nodejoin.Settings{}, &NoJoinSettings{Why: fmt.Errorf("one of this node's holds ${%s} in its value, which the machine would "+
			"take for a variable of its own", named[0])}
	}
	if _, err := config.ParseBootstrap(text, config.EnvOnly()); err != nil {
		return nodejoin.Settings{}, &NoJoinSettings{Why: err}
	}
	return nodejoin.Settings{File: settingsHead + string(text), Beside: beside}, nil
}

// dialsAs is how a machine reaches the broker that a node with stream dials, and what the files hold that it signs in with, which the
// machine keeps in dir.
func dialsAs(stream config.Stream, dir string) (config.Stream, map[string][]byte, error) {
	elsewhere := func(host string) bool { return !httpx.LoopbackHost(host) }
	if !slices.ContainsFunc(jetstream.ServerHosts(stream.URL), elsewhere) {
		return config.Stream{}, nil, errors.New("no other machine reaches the broker at the address that stream.url names")
	}
	out := config.Stream{Type: stream.Type, URL: stream.URL, Token: stream.Token}
	beside := map[string][]byte{}
	size := 0
	for _, file := range []struct {
		setting, from, name string
		to                  *string
	}{
		{"stream.credentials", stream.Credentials, "nats.creds", &out.Credentials},
		{"stream.tls.ca", stream.TLS.CA, "nats-ca.pem", &out.TLS.CA},
		{"stream.tls.cert", stream.TLS.Cert, "nats-cert.pem", &out.TLS.Cert},
		{"stream.tls.key", stream.TLS.Key, "nats-key.pem", &out.TLS.Key},
	} {
		if file.from == "" {
			continue
		}
		held, err := os.ReadFile(file.from)
		if err != nil {
			return config.Stream{}, nil, fmt.Errorf("the file of %s can't be read here: %w", file.setting, err)
		}
		if size += len(held); size > nodejoin.MaxBesideBytes {
			return config.Stream{}, nil, fmt.Errorf("the files that stream names take more than %d bytes with that of %s", nodejoin.MaxBesideBytes,
				file.setting)
		}
		beside[file.name], *file.to = held, path.Join(dir, file.name)
	}
	return out, beside, nil
}
