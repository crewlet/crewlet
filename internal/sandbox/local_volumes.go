package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
)

// volumesRecord names, in a container box's records, every directory below its home
// that is a mount of its own, by its path there: an operator's run_args or the image's
// VOLUME put it there, and the engine host sees an empty directory in its place.
//
// A VOLUME IS TOLD IN TWO WAYS, which name the same ones. What landed beyond the home is
// emptied inside a container, so the script asks there which filesystem holds it
// ([landedEmptyScript]). A harness's login is judged from the engine host, and as the box
// ends or is kept too, when no container of it may run: so the mounts are asked of the
// runtime and recorded while one does.
const volumesRecord = "volumes"

// recordVolumes asks the runtime what container, just started for the box at layout,
// has mounted below its home, which its command line does not say of an image's own.
//
// ONE THAT CANNOT BE ASKED ENDS NO LAUNCH: it is said, and the box is judged by what an
// earlier container of it had, or as with none.
func (l *Local) recordVolumes(ctx context.Context, layout boxLayout, container string) {
	below, err := l.volumesBelowHome(ctx, container)
	if err == nil {
		var blob []byte
		if blob, err = json.Marshal(below); err == nil {
			err = writeRecord(layout, volumesRecord, blob)
		}
	}
	if err != nil {
		localLog.Warn("local_sandbox_volumes_unread", "sandbox_id", layout.id, "error", err.Error(),
			"detail", "what is mounted in the box's home could not be read or recorded, so a harness's login "+
				"directory that is a volume is taken for the home's own")
	}
}

// volumesBelowHome is every mount of container below the box's home, by its path there.
// A `--tmpfs` ONE IS IN A LIST OF ITS OWN: Docker leaves it out of its mounts, and Podman
// every tmpfs, and both name it in the host configuration. That is read whole, since a
// template that asks a runtime for a field it lacks answers nothing at all.
func (l *Local) volumesBelowHome(ctx context.Context, container string) ([]string, error) {
	res, err := runHost(ctx, l.cli.command(0, "container", "inspect", "--format", `{"Mounts":{{json .Mounts}},"HostConfig":{{json .HostConfig}}}`, container))
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		return nil, fmt.Errorf("inspecting container %s: %w", container, err)
	}
	var mounted struct {
		Mounts []struct {
			Destination string `json:"Destination"`
		} `json:"Mounts"`
		HostConfig struct {
			Tmpfs map[string]string `json:"Tmpfs"` // its options, by its path
		} `json:"HostConfig"`
	}
	if err = json.Unmarshal([]byte(res.Stdout), &mounted); err != nil {
		return nil, fmt.Errorf("the mounts of container %s: %w", container, err)
	}
	at := slices.Collect(maps.Keys(mounted.HostConfig.Tmpfs))
	for _, m := range mounted.Mounts {
		at = append(at, m.Destination)
	}
	below := []string{}
	for _, one := range at {
		if rel, within := strings.CutPrefix(path.Clean(one), DefaultHome+"/"); within {
			below = append(below, rel)
		}
	}
	slices.Sort(below)
	return slices.Compact(below), nil
}

// volumeAt is the volume below the box's home that rel, a path there, lies at or in,
// "" for none.
func (l boxLayout) volumeAt(rel string) string {
	if l.seenHome == "" {
		return ""
	}
	blob, err := readRecord(l, volumesRecord)
	if err != nil {
		return "" // none recorded, as before its first container starts
	}
	var below []string
	if json.Unmarshal(blob, &below) != nil {
		return ""
	}
	if i := slices.IndexFunc(below, func(volume string) bool { return beneathOrAt(volume, rel) }); i >= 0 {
		return below[i]
	}
	return ""
}
