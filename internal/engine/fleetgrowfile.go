package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/store"
)

// WHAT THE THREE GO BY ONCE THE COMPANY HAS GROWN is each one's own settings file with a patch over it: a member's broker in place of the
// one that ran alone or of the link to it, and new places for the data. THE OLD PLACES ARE NEVER WRITTEN TO, so that a server which goes
// back does so by its old file and nothing else.
//
// THE PATCH LIES BESIDE THE FILE UNTIL THE DATA HAS MOVED, and not the text that it makes: what somebody writes into the file meanwhile
// stands.

// growCluster is the name of the cluster that a company grows into. Nothing else is told by it than that its members belong together.
const growCluster = "crewlet"

// growPlan is a growth as each of the three makes its own settings from it.
type growPlan struct {
	ID      string                    `json:"id"`
	Keeper  string                    `json:"keeper"`
	Servers []coord.FleetGrowthServer `json:"servers"`
	Port    int                       `json:"port"`
	// Workers is that the two others may take the fleet's duties too, and Retention is when the company's logs are trimmed, as the
	// keeper's file says it ([config.FleetWide]), nil where it says nothing.
	Workers   bool           `json:"workers,omitempty"`
	Retention map[string]any `json:"retention,omitempty"`
}

// growPlanOf is the plan of g, whose keeper goes by b and has given, its file's settings.
func growPlanOf(g coord.FleetGrowth, b *config.Bootstrap, given map[string]any) growPlan {
	plan := growPlan{ID: g.ID, Keeper: g.Keeper, Servers: g.Servers, Port: g.Port, Workers: !b.PlatformMail.On()}
	if stream, ok := given["stream"].(map[string]any); ok {
		plan.Retention, _ = stream["tracker_retention"].(map[string]any)
	}
	return plan
}

// growPlaces is where a server keeps its data from then on, and where it did.
type growPlaces struct {
	New []string `json:"new"`
	Old []string `json:"old"`
}

// patch is what node's settings file, which comes to b, changes by, and the places that it names.
func (p growPlan) patch(node string, b *config.Bootstrap) (map[string]any, growPlaces, error) {
	i := slices.IndexFunc(p.Servers, func(s coord.FleetGrowthServer) bool { return s.Node == node })
	if i < 0 || len(p.ID) < growPlaceID {
		return nil, growPlaces{}, fmt.Errorf("engine: %s is none of the servers of this growth", node)
	}
	if b.Store.Path == "" || strings.HasPrefix(b.Store.Path, ":memory:") || node == p.Keeper && b.Stream.StoreDir == "" {
		return nil, growPlaces{}, errors.New("it keeps its data in memory")
	}
	var peers []any
	for _, s := range p.Servers {
		if s.Node != node {
			peers = append(peers, "nats://"+net.JoinHostPort(s.Address, strconv.Itoa(p.Port)))
		}
	}
	replicated, streams := store.ReplicatedPath(b.Store.Path, b.Store.ReplicatedPath), b.Stream.StoreDir
	places := growPlaces{Old: []string{b.Store.Path, replicated}}
	if streams == "" {
		streams = filepath.Join(filepath.Dir(b.Store.Path), "streams")
	} else {
		places.Old = append(places.Old, streams)
	}
	places.New = []string{p.beside(b.Store.Path), p.beside(replicated), p.beside(streams)}
	storage := map[string]any{"path": places.New[0], "replicated_path": places.New[1]}
	stream := map[string]any{"store_dir": places.New[2], "replicas": json.Number(strconv.Itoa(len(p.Servers))),
		"cluster": map[string]any{"name": growCluster, "port": json.Number(strconv.Itoa(p.Port)),
			"advertise": net.JoinHostPort(p.Servers[i].Address, strconv.Itoa(p.Port)), "peers": peers}}
	out := map[string]any{"store": storage, "stream": stream}
	if node == p.Keeper {
		return out, places, nil
	}
	roles, err := b.Node.RoleSet()
	if err != nil {
		return nil, growPlaces{}, err
	}
	names := append(roles.Names(), string(placement.RoleData))
	if p.Workers {
		names = append(names, string(placement.RoleWorkers))
	}
	var given []any
	for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
		given = append(given, name)
	}
	out["node"] = map[string]any{"roles": given}
	storage["scratch"], stream["leaf"] = nil, nil
	if p.Retention != nil {
		stream["tracker_retention"] = p.Retention
	}
	return out, places, nil
}

// growPlaceID is how much of a growth's id the places are named by, and grownBefore what an earlier one left in a name.
const growPlaceID = 8

var grownBefore = regexp.MustCompile(`-[0-9a-f]{8}$`)

// beside is the new place for what is at path: on the same disk, since it is in the same folder, and told from every other growth's.
func (p growPlan) beside(path string) string {
	dir, name := filepath.Split(filepath.Clean(path))
	ext := filepath.Ext(name)
	return dir + grownBefore.ReplaceAllString(strings.TrimSuffix(name, ext), "") + "-" + p.ID[:growPlaceID] + ext
}

// canBeMade is why no new place can be made beside one of places, nil where each can.
func (places growPlaces) canBeMade() error {
	for _, path := range places.Old {
		dir := filepath.Dir(path)
		if _, err := os.Stat(path); err == nil && !machine.SameVolume(path, dir) {
			return fmt.Errorf("%s is a disk of its own, and the data's new place is a folder beside the old one: keep it in a folder on that disk", path)
		}
	}
	for _, path := range places.New {
		if err := unix.Access(filepath.Dir(path), unix.W_OK|unix.X_OK); err != nil {
			return fmt.Errorf("the data's new place is in %s, where Crewlet may not write: %w", filepath.Dir(path), err)
		}
	}
	return nil
}

// become is what patch makes of the settings file as it is now, and why that can't be.
func (s *SettingsFile) become(by settingsReader, patch func(*config.Bootstrap) (map[string]any, error)) (base, text []byte, is *config.Bootstrap, err error) {
	now, err := s.read(by)
	switch {
	case err != nil:
		return nil, nil, nil, err
	case now.holds == nil || now.says.Refusal != nil:
		return nil, nil, nil, now.says.Refusal
	}
	was, err := now.holds.Becomes(map[string]any{}, nil)
	if err != nil {
		return nil, nil, nil, refusedSettings(err)
	}
	if err = s.Over(was.Is); err != nil {
		return nil, nil, nil, refusedSettings(err)
	}
	asked, err := patch(was.Is)
	if err != nil {
		return nil, nil, nil, err
	}
	changed, err := now.holds.Becomes(asked, nil)
	if err == nil {
		if err = s.Flags.Overrides(changed.Moves); err == nil {
			err = s.Over(changed.Is)
		}
	}
	if err != nil {
		return nil, nil, nil, refusedSettings(err)
	}
	if changed.Text == nil {
		return nil, nil, nil, &SettingsRefusal{Code: SettingsByHand, Detail: changed.ByHand}
	}
	return now.lies.Text(), changed.Text, changed.Is, nil
}

// growNote is what a server is in the middle of ([settingsfile.File.Moving]), for whichever process of it is next.
type growNote struct {
	ID     string   `json:"id"`
	Keeper string   `json:"keeper"`
	Step   growPart `json:"step"`
	// Patch is what its settings file changes by once the data is there.
	Patch map[string]any `json:"patch"`
	growPlaces
	// Backup is where the keeper takes the backup that is restored.
	Backup string `json:"backup,omitempty"`
	// Why is what a growth failed by, as its keeper saw it, and Since when it was over, by this server's own clock.
	Why   string    `json:"why,omitempty"`
	Since time.Time `json:"since,omitzero"`
}

// growPart is how far a server's own part in it has come.
type growPart string

const (
	// growWaits is that the data is to come, or on the keeper to go.
	growWaits growPart = "waits"
	// growEnds is that the cluster has all of it, and is being told so, from where there is no way back: the keeper's alone.
	growEnds growPart = "ends"
	// growOver is that it goes by its new file, and the old places go once [growKeepsOld] is over.
	growOver growPart = "over"
	// growFails is that the keeper goes by its old file again, and the company isn't told yet.
	growFails growPart = "fails"
)

// growNoteOf is what node is in the middle of, nil for nothing.
func growNoteOf(s *SettingsFile, node string) (*growNote, error) {
	if s == nil || s.File == nil {
		return nil, nil
	}
	raw, err := s.File.Moving(node)
	if err != nil || raw == nil {
		return nil, err
	}
	numbers := json.NewDecoder(strings.NewReader(string(raw)))
	numbers.UseNumber()
	var note growNote
	if err = numbers.Decode(&note); err != nil {
		return nil, fmt.Errorf("engine: read what %s is in the middle of: %w", node, err)
	}
	return &note, nil
}

// keep has the next process of node find it.
func (n *growNote) keep(s *SettingsFile, node string) error {
	raw, err := json.Marshal(n)
	if err != nil {
		return err
	}
	return s.File.SetMoving(node, raw)
}

// clearPlaces removes what is at each of places: a folder whole, and a database with all that the store and a restore keep beside it. A
// PLACE THAT ISN'T THERE IS ONE THAT WENT.
func clearPlaces(places []string) error {
	var errs []error
	for _, path := range places {
		is, err := os.Lstat(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		if err == nil && is.IsDir() {
			errs = append(errs, os.RemoveAll(path))
			continue
		}
		of := &config.Bootstrap{Store: config.Store{Path: path}}
		errs = append(errs, store.RemoveNodes(path))
		for _, beside := range []string{RestoreMarker(of), RestoredNote(of)} {
			if err = os.Remove(beside); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
