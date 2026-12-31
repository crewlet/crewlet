package engine

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/secrets"
)

// WHAT THIS NODE SEALS AND SIGNS WITH is built here, once, as it starts, and reads the keys at every use ([keyring.Source]): one
// that is renewed reaches all of it while the node runs. Whatever is added goes by the same keys, never by a copy of them.

// fleetKeys is the keys that the whole fleet seals and signs under, as this node goes by them: the same ones, in the three shapes
// that they are read in.
type fleetKeys interface {
	// Sealing is what is encrypted: the company's secrets, its documents, what people type.
	Sealing() keyring.Source[secrets.Keyring]
	// Signing is what the logs' records are signed under, and what nodes ask each other.
	Signing() recordseal.Source
	// Tokens is what every other token and request is signed under.
	Tokens() runtoken.Source
}

// fileKeys is the keys in a node's own file.
type fileKeys struct {
	sealing secrets.Keyring
	tokens  runtoken.Material
}

// keysIn is the keys in boot's file, or why it has none that are usable: it holds none, or they are still wrapped
// ([config.Secrets.OpenFromVault]).
func keysIn(boot *config.Bootstrap) (fileKeys, error) {
	if boot == nil {
		return fileKeys{}, fmt.Errorf("engine: no bootstrap config, so no keyring")
	}
	sealing, err := boot.Secrets.Keyring()
	if err != nil {
		return fileKeys{}, fmt.Errorf("engine: secrets keyring: %w", err)
	}
	if err = sealing.Validate(); err != nil {
		return fileKeys{}, fmt.Errorf("engine: secrets keyring: %w", err)
	}
	tokens, err := boot.Secrets.TokenMaterial()
	if err != nil {
		return fileKeys{}, fmt.Errorf("engine: secrets keyring: %w", err)
	}
	return fileKeys{sealing: sealing, tokens: tokens}, nil
}

// Sealing implements [fleetKeys].
func (k fileKeys) Sealing() keyring.Source[secrets.Keyring] { return k.sealing }

// Signing implements [fleetKeys].
func (k fileKeys) Signing() recordseal.Source {
	ring := recordseal.Keyring{ActiveID: k.tokens.ActiveID, Keys: make([]recordseal.Key, 0, len(k.tokens.Keys))}
	for _, key := range k.tokens.Keys {
		ring.Keys = append(ring.Keys, recordseal.Key{ID: key.ID, Material: key.Material})
	}
	return ring
}

// Tokens implements [fleetKeys].
func (k fileKeys) Tokens() runtoken.Source { return k.tokens }

// buildSigners builds them over keys: each is described at the field of [Engine] that it is kept in. opts lends a bridge or a
// receiver, boxes is the addresses that a box dials, and clock is the fleet's time, which every token below is stamped and judged on.
func (e *Engine) buildSigners(keys fleetKeys, opts Options, boxes BoxURLs, clock fleettime.Clock) (err error) {
	e.keys = keys
	if e.cipher, err = secrets.NewCipher(keys.Sealing()); err != nil {
		return fmt.Errorf("engine: secrets keyring: %w", err)
	}
	// A model's sign-in and its entry have the same ids on every node and after every start.
	e.plans = harness.FleetPlans(e.deriveKey)
	e.boxOwner.fleet = fleetBoxOwner(e.deriveKey(fleetBoxOwnerInfo), e.id)

	ring := keys.Signing()
	if e.envelopes, err = estate.NewEnvelopes(ring); err != nil {
		return fmt.Errorf("engine: the estate's envelopes: %w", err)
	}
	if e.brokerWire, err = newBrokerWire(ring); err != nil {
		return err
	}
	if e.nodeWire, err = newNodeOrderWire(ring); err != nil {
		return err
	}
	if e.steers, err = newSteerDesk(e.id, ring, idsHeld(e.metrics)); err != nil {
		return err
	}
	if e.codeSearchWire, err = newCodeSearchWire(ring); err != nil {
		return err
	}
	if e.codeRepairWire, err = newCodeRepairWire(ring); err != nil {
		return err
	}
	// No instruction, and sealed all the same: a frame names people (presence.go).
	if e.presenceWire, err = newPresenceWire(ring); err != nil {
		return err
	}
	if e.peopleWire, err = newPeopleWire(ring); err != nil {
		return err
	}
	// No instruction either: its answers are pushed to a peer's sockets as this node's appliers' work (liverelay.go).
	if e.relayWire, err = newRelayWire(ring); err != nil {
		return err
	}
	// What a screen carries is shown to a person as the box's browser (browserscreen.go).
	if e.screenWires, err = screen.NewWires(ring); err != nil {
		return err
	}
	if e.screenPublisher, err = screen.NewPublisher(screen.PublisherOptions{Broker: e.backends.Queue, Wires: e.screenWires}); err != nil {
		return err
	}
	if e.inputWires, err = control.NewWires(ring); err != nil {
		return err
	}
	if e.answers, err = sandbox.NewAnswerSeal(ring); err != nil {
		return err
	}
	if e.leads, err = sandbox.NewLeadSeal(ring); err != nil {
		return err
	}

	// A box's three credentials, and a check's: the node that launches it mints them, and whichever node it dials verifies them.
	tokens := keys.Tokens()
	if e.bridge = opts.Bridge; e.bridge == nil {
		if e.bridge, err = mcpbridge.Build(boxes.Bridge.URL, tokens, opts.BoxHostURL, clock); err != nil {
			return fmt.Errorf("engine: tool bridge: %w", err)
		}
	}
	if e.sandboxOtel = opts.OtelReceiver; e.sandboxOtel == nil {
		if e.sandboxOtel, err = sandbox.BuildOtelReceiver(getenv(e.environ), tokens, opts.BoxHostURL, clock); err != nil {
			return fmt.Errorf("engine: sandbox telemetry: %w", err)
		}
	}
	if e.boxTokens, err = host.NewBoxTokens(tokens, clock); err != nil {
		return fmt.Errorf("engine: box tokens: %w", err)
	}
	if e.checkTokens, err = host.NewCheckTokens(tokens, clock); err != nil {
		return fmt.Errorf("engine: check tokens: %w", err)
	}
	return nil
}
