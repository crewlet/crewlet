package boxhelper_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/control"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/live"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/seat"
)

// recorder is a box that keeps every file written into it, in order, and
// refuses the one call numbered refuseAt (from 0) with refusal, if it is set,
// taking every call after it.
type recorder struct {
	calls    int
	paths    []string
	bodies   map[string][]byte
	refuseAt int
	refusal  error
}

func (r *recorder) WriteFile(_ context.Context, path string, content []byte) error {
	call := r.calls
	r.calls++
	if r.refusal != nil && call == r.refuseAt {
		return r.refusal
	}
	if r.bodies == nil {
		r.bodies = map[string][]byte{}
	}
	r.paths = append(r.paths, path)
	r.bodies[path] = bytes.Clone(content)
	return nil
}

// THE BOX IS WRITTEN THE EMBEDDED HELPER, THEN A CONFIG NAMING IT: Files in
// order, the committed manifest and lock as tree-package.json and
// tree-package-lock.json, then config.json: Version, release, digests, floors,
// sandbox, every block and the engine's words from their constants, and bounds
// that nest: npm's fetches in the install's, a launch in the supervisor's
// wait, both in ensure's deadline, under EnsureTimeout and a takeover; a state
// in a relay.sock header; a smaller oversize capture; a relay's frame given up
// before a post, a post before a poll, a poll past two seat leases and a post.
//
// Mutations, each red: config.json first; the digest over the lock alone; a 30
// s fetch timeout; oversize_quality a literal 70; a poll given up at 60 s; the
// closing words a copy.
func TestTheBoxIsWrittenTheEmbeddedHelperThenAConfigNamingIt(t *testing.T) {
	t.Parallel()
	const home = "/home/user"
	folder := home + "/.crewlet/browser-box"
	if got := boxhelper.Folder(home); got != folder {
		t.Fatalf("Folder(%q) is %q, want %q", home, got, folder)
	}
	box := &recorder{}
	if err := boxhelper.Write(t.Context(), box, home, boxhelper.Settings{Sandbox: browser.SandboxWaived}); err != nil {
		t.Fatal(err)
	}
	manifest, lock := committedTree(t)
	var want []string
	for _, f := range boxhelper.Files() {
		want = append(want, folder+"/"+f.Name)
		if !bytes.Equal(box.bodies[folder+"/"+f.Name], f.Body) {
			t.Errorf("%s is not written byte for byte", f.Name)
		}
	}
	want = append(want, folder+"/tree-package.json", folder+"/tree-package-lock.json", folder+"/config.json")
	if !slices.Equal(box.paths, want) {
		t.Fatalf("Write wrote %q, want %q in that order", box.paths, want)
	}
	for name, body := range map[string][]byte{"tree-package.json": manifest, "tree-package-lock.json": lock} {
		if !bytes.Equal(box.bodies[folder+"/"+name], body) {
			t.Errorf("%s is not the committed tree/%s byte for byte", name, strings.TrimPrefix(name, "tree-"))
		}
	}

	var pkg struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(manifest, &pkg); err != nil {
		t.Fatal(err)
	}
	m, l := sha256.Sum256(manifest), sha256.Sum256(lock)
	digest := sha256.Sum256([]byte(hex.EncodeToString(m[:]) + "\n" + hex.EncodeToString(l[:]) + "\n"))
	raw := box.bodies[folder+"/config.json"]
	var config map[string]any
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatalf("config.json %q: %v", raw, err)
	}
	for key, want := range map[string]any{
		"v": 1.0, "helper": boxhelper.Version(), "pin": pkg.Dependencies["@playwright/mcp"],
		"pin_digest": hex.EncodeToString(digest[:])[:12], "installed_digest": committedInstalled(t),
		"node_floor": float64(boxhelper.MinNodeMajor), "npm_floor": float64(boxhelper.MinNPMMajor),
		"sandbox": "waived",
	} {
		if got := config[key]; got != want {
			t.Errorf("config.json's %s is %v, want %v", key, got, want)
		}
	}

	// count is the whole number object holds at key, failing t on anything
	// else.
	count := func(object map[string]any, key string) int {
		n, ok := object[key].(float64)
		if !ok || n < 0 || n != math.Trunc(n) {
			t.Fatalf("config.json's %s is %v in %v, not a whole number", key, object[key], object)
		}
		return int(n)
	}
	install, _ := config["install"].(map[string]any)
	timeout, fetch := count(install, "timeout_ms"), count(install, "fetch_timeout_ms")
	retries, wait := count(install, "fetch_retries"), count(install, "fetch_retry_wait_ms")
	grace, deadline := count(config, "stop_grace_ms"), count(config, "ensure_deadline_ms")
	launch, supervisor := count(config, "launch_timeout_ms"), count(config, "supervisor_wait_ms")
	if timeout == 0 || fetch == 0 || wait == 0 || grace == 0 || launch == 0 {
		t.Errorf("config.json's bounds are %v, stop_grace_ms %d and launch_timeout_ms %d: each is a time, above "+
			"zero", install, grace, launch)
	}
	if tries := (retries+1)*fetch + retries*wait; tries > timeout {
		t.Errorf("npm's own tries of a silent registry take %d ms, past install.timeout_ms %d: it would read as "+
			"timeout, never as the registry_unreachable npm says", tries, timeout)
	}
	if launch >= supervisor {
		t.Errorf("launch_timeout_ms %d is not under supervisor_wait_ms %d: a hung launch would read as the "+
			"supervisor's silence, not its own timeout", launch, supervisor)
	}
	if steps := timeout + grace + supervisor; steps > deadline {
		t.Errorf("an install's bound, its grace and the supervisor's wait take %d ms, past ensure_deadline_ms %d",
			steps, deadline)
	}
	engine := int(boxhelper.EnsureTimeout / time.Millisecond)
	if takeover := count(config, "lock_takeover_ms"); deadline >= engine || takeover <= engine {
		t.Errorf("ensure_deadline_ms %d and lock_takeover_ms %d, with EnsureTimeout %d ms: ensure answers before "+
			"the engine's bound, and a lock is taken over only once a whole ensure is past it", deadline, takeover,
			engine)
	}

	frames, _ := config["frames"].(map[string]any)
	state, _ := config["state"].(map[string]any)
	relay, _ := config["relay"].(map[string]any)
	mcp, _ := config["mcp"].(map[string]any)
	// A person's control's bounds are read where they are declared: the lease
	// class's TTL and its count of ends from coord, never a copy, so a box
	// keeps a hold no longer than the seat's holder states one, and as many
	// ends untold as the hub keeps for it; the dialogs a state lists, and a
	// person's input, from the bounds the hub reads them to; a person's event
	// bounded as the model's action is; and the guard's depth, control's own.
	for block, want := range map[string]map[string]any{
		"control": {"arm_limit_ms": int(browser.ArmLimit / time.Millisecond),
			"ttl_max_ms": int(coord.BrowserControlTTL / time.Millisecond), "words_bytes": browser.MaxHoldWordsBytes,
			"untold": coord.MaxBrowserControlEnds, "report_bytes": browser.MaxOutcomeBytes - len(`,"hubs":`) - 16,
			"report_origins": browser.MaxReportOrigins, "origin_bytes": browser.MaxOriginBytes,
			"report_tabs": browser.MaxReportTabs, "dialogs": browser.MaxDialogs,
			"dialog_chars": browser.MaxDialogMessageChars, "default_chars": browser.MaxTitleChars,
			"gap_ms": int(browser.InputBudget / time.Millisecond), "records": browser.MaxOutcomeRecords,
			"event_ms": count(mcp, "action_ms"), "batch_events": browser.MaxBatchEvents,
			"clicks": browser.MaxClicks, "wheel_delta": browser.MaxWheelDelta, "options": browser.MaxSelectOptions,
			"label_chars": browser.MaxTitleChars, "value_bytes": browser.MaxOptionValueBytes,
			"text_chars": browser.MaxTextChars, "guard_frames": control.GuardFrames, "guard_roots": control.GuardRoots},
		"frames": {"quality": browser.FrameQuality, "max_width": browser.MaxFrameWidth,
			"max_height": browser.MaxFrameHeight, "max_bytes": browser.MaxFrameBytes,
			"meta_bytes": browser.MaxFrameMetaBytes, "jpeg_header_bytes": browser.JPEGHeaderBytes,
			"device_max": browser.MaxDeviceSize, "scale_min": browser.MinPageScale, "scale_max": browser.MaxPageScale,
			"watch_fps": browser.WatchFPS, "control_fps": browser.ControlFPS, "oversize_quality": live.OversizeQuality,
			"oversize_scale": live.OversizeScale, "kept": live.FramesKept, "tag_drop_ms": live.TagDropMS,
			"tag_batches_max": browser.MaxTagBatches, "box_ms_max": browser.MaxLatencyMS},
		"state": {"max_bytes": browser.MaxStateBytes, "max_tabs": browser.MaxTabs,
			"title_chars": browser.MaxTitleChars, "url_bytes": browser.MaxURLBytes, "title_ms": live.TitleMS},
		"relay": {"wiring_v": browser.RelayWiringVersion, "header_bytes": live.MaxHeaderBytes,
			"retry_base_ms": live.RetryBaseMS, "retry_ceiling_ms": live.RetryCeilingMS, "retry_jitter": live.RetryJitter,
			"frame_give_up_ms": live.FrameGiveUpMS, "post_give_up_ms": live.PostGiveUpMS,
			"poll_give_up_ms": live.PollGiveUpMS, "post_gap_ms": 1000 / browser.ReportRate, "term_ms": live.TermMS,
			"parent_ms": live.ParentMS, "log_bytes": live.LogBytes, "body_bytes": browser.MaxPollAnswerBytes,
			"checkin_bytes": browser.MaxCheckinBytes, "outcome_bytes": browser.MaxOutcomeBytes,
			"outcome_give_up_ms": live.OutcomeGiveUpMS},
	} {
		got, _ := config[block].(map[string]any)
		for key, v := range want {
			if f, ok := got[key].(float64); !ok || f != toFloat(v) {
				t.Errorf("config.json's %s.%s is %v, want %v, its constant's", block, key, got[key], v)
			}
		}
		if len(got) != len(want) {
			t.Errorf("config.json's %s holds %d keys, want the %d its constants name", block, len(got), len(want))
		}
	}
	// The engine's words, byte for byte, never a copy: the box holds no
	// sentence of its own.
	if words, _ := config["words"].(map[string]any); !reflect.DeepEqual(words, map[string]any{
		"closing": browser.ClosingWords, "tabs": browser.TabsWords, "opened": browser.OpenedWords,
		"closed": browser.ClosedWords, "more": browser.MoreWords}) {
		t.Errorf("config.json's words are %v, want internal/browser's closing words and those it tells tabs in",
			words)
	}
	if header := count(relay, "header_bytes"); header <= count(state, "max_bytes") || header < count(frames, "meta_bytes") {
		t.Errorf("relay.header_bytes %d holds no state of %d bytes with its record's own fields, or no frame's "+
			"metadata", header, count(state, "max_bytes"))
	}
	if count(frames, "oversize_quality") >= count(frames, "quality") || toFloat(frames["oversize_scale"]) >= 1 {
		t.Errorf("the oversize capture is at quality %v and scale %v: a frame past its bound is replaced by a "+
			"smaller one", frames["oversize_quality"], frames["oversize_scale"])
	}
	frameGiveUp, post, poll := count(relay, "frame_give_up_ms"), count(relay, "post_give_up_ms"),
		count(relay, "poll_give_up_ms")
	leases := int(2 * seat.SeatLeaseTTL / time.Millisecond)
	if frameGiveUp >= post || post >= poll || poll <= leases+post {
		t.Errorf("the relay gives up a frame at %d ms, a post at %d and a poll at %d: each past the last, and a poll "+
			"past two seat leases of holder wait, %d ms, and the hold a post is bounded by", frameGiveUp, post, poll,
			leases)
	}
	if count(relay, "body_bytes") < browser.MaxPollAnswerBytes || count(relay, "retry_ceiling_ms") < count(relay,
		"retry_base_ms") {
		t.Errorf("the relay reads %d bytes of an answer, under a poll's answer's bound, or retries from %d ms to %d",
			count(relay, "body_bytes"), count(relay, "retry_base_ms"), count(relay, "retry_ceiling_ms"))
	}
}

// toFloat is a constant as encoding/json decodes it.
func toFloat(v any) float64 {
	switch n := v.(type) {
	case int:
		return float64(n)
	case float64:
		return n
	}
	return math.NaN()
}

// A WRITE THE BOX REFUSES REACHES THE CALLER AS ITSELF: whichever file of
// Write's the box refuses, the call stops there, writing nothing after it,
// and returns the refusal wrapped, so errors.Is still tells it (a backend on
// the engine host refuses a path holding anything but a regular file with a
// sentinel of its own) and its words name the path refused.
//
// Mutations, each red: wrap with %v; go on writing after a refusal.
func TestAWriteTheBoxRefusesReachesTheCallerAsItself(t *testing.T) {
	t.Parallel()
	refusal := errors.New("the stand-in box refuses this path")
	settings := boxhelper.Settings{Sandbox: browser.SandboxRequired}
	whole := &recorder{}
	if err := boxhelper.Write(t.Context(), whole, "/home/user", settings); err != nil ||
		len(whole.paths) != len(boxhelper.Files())+3 {
		t.Fatalf("Write wrote %q (%v), want %d files", whole.paths, err, len(boxhelper.Files())+3)
	}
	for at, path := range whole.paths {
		box := &recorder{refuseAt: at, refusal: refusal}
		err := boxhelper.Write(t.Context(), box, "/home/user", settings)
		if !errors.Is(err, refusal) || err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("Write refused at %s returned %v, want the refusal, wrapped, naming the path", path, err)
		}
		if !slices.Equal(box.paths, whole.paths[:at]) {
			t.Errorf("Write refused at %s wrote %q, want %q and nothing after", path, box.paths, whole.paths[:at])
		}
	}
}

// A SANDBOX NOBODY RESOLVED IS REFUSED, NEVER READ AS EITHER: Write refuses
// settings whose sandbox is unset or off the list, naming the setting, before
// it writes a single file, so a launch that skipped resolving its cell's
// chromium_sandbox never runs a box's browser on a guess.
//
// Mutation: read an unset sandbox as required (the zero row writes a box).
func TestASandboxNobodyResolvedIsRefusedNeverReadAsEither(t *testing.T) {
	t.Parallel()
	for _, sandbox := range []browser.ChromiumSandbox{"", "off", "Required"} {
		box := &recorder{}
		err := boxhelper.Write(t.Context(), box, "/home/user", boxhelper.Settings{Sandbox: sandbox})
		if err == nil || !strings.Contains(err.Error(), "chromium_sandbox") || len(box.paths) > 0 {
			t.Errorf("Write with sandbox %q returned %v and wrote %q, want a refusal naming chromium_sandbox and "+
				"nothing written", sandbox, err, box.paths)
		}
	}
}

// A CONFIG OF ANOTHER LIVE SHAPE IS REFUSED WHOLE: readConfig refuses a
// config.json whose frames, state, relay, control or words block is missing,
// or holds a key missing, of another type, or past its range, a closing
// sentence past a sentence's bound among them, naming the key, so a box never
// runs its live view, a person's hold or the dialogs it lists on a bound it
// guessed, the guard's depth among them, nor tells the model words of its
// own; the engine's own is read. On each Node, whose JSON and numbers the
// helper reads them with.
//
// Mutations, each red: read frames without holding it to its shape; read
// control so; read words so.
func TestAConfigOfAnotherLiveShapeIsRefusedWhole(t *testing.T) {
	cases := []struct {
		block, key string
		value      any // nil leaves the key out
	}{
		{"frames", "", nil}, {"state", "", nil}, {"relay", "", nil},
		{"frames", "quality", 0}, {"frames", "quality", 101}, {"frames", "quality", "70"},
		{"frames", "max_width", 0}, {"frames", "max_height", nil}, {"frames", "max_bytes", 0},
		{"frames", "meta_bytes", -1}, {"frames", "jpeg_header_bytes", 3}, {"frames", "device_max", 0},
		{"frames", "scale_min", 0}, {"frames", "scale_max", 0.05}, {"frames", "watch_fps", 0},
		{"frames", "watch_fps", 61}, {"frames", "oversize_quality", nil}, {"frames", "oversize_scale", 1.5},
		{"frames", "oversize_scale", 0}, {"frames", "kept", 0}, {"frames", "kept", 1001}, {"frames", "kept", nil},
		{"frames", "control_fps", 0}, {"frames", "control_fps", 61}, {"frames", "control_fps", nil},
		{"frames", "tag_drop_ms", 0}, {"frames", "tag_drop_ms", "250"}, {"frames", "tag_batches_max", 0},
		{"frames", "tag_batches_max", 1001}, {"frames", "tag_batches_max", nil}, {"frames", "box_ms_max", nil},
		{"state", "max_bytes", 0}, {"state", "max_tabs", 1001}, {"state", "title_chars", -1},
		{"state", "url_bytes", nil}, {"state", "title_ms", 0}, {"relay", "header_bytes", 1},
		{"relay", "wiring_v", 0}, {"relay", "retry_base_ms", nil}, {"relay", "retry_ceiling_ms", 50},
		{"relay", "retry_jitter", 1}, {"relay", "retry_jitter", -0.1}, {"relay", "frame_give_up_ms", 0},
		{"relay", "post_give_up_ms", nil}, {"relay", "poll_give_up_ms", 0}, {"relay", "post_gap_ms", 0},
		{"relay", "term_ms", nil}, {"relay", "parent_ms", 0}, {"relay", "log_bytes", 0}, {"relay", "body_bytes", nil},
		{"relay", "checkin_bytes", 0}, {"relay", "outcome_bytes", 0}, {"relay", "outcome_give_up_ms", nil},
		{"control", "", nil}, {"control", "arm_limit_ms", 0}, {"control", "ttl_max_ms", nil},
		{"control", "ttl_max_ms", "30000"}, {"control", "words_bytes", 0}, {"control", "untold", 0},
		{"control", "untold", 65}, {"control", "untold", "4"}, {"control", "untold", nil},
		{"control", "report_bytes", 0}, {"control", "report_origins", nil}, {"control", "report_origins", 1001},
		{"control", "origin_bytes", 0}, {"control", "report_tabs", "16"},
		{"control", "dialogs", 0}, {"control", "dialogs", 1001}, {"control", "dialogs", nil},
		{"control", "dialog_chars", -1}, {"control", "dialog_chars", "1000"}, {"control", "default_chars", nil},
		{"control", "default_chars", 1.5}, {"control", "gap_ms", 0}, {"control", "gap_ms", nil},
		{"control", "records", 0}, {"control", "records", 1001}, {"control", "event_ms", "5000"},
		{"control", "batch_events", 0}, {"control", "batch_events", 1001}, {"control", "clicks", 11},
		{"control", "clicks", 0}, {"control", "wheel_delta", 100_001}, {"control", "options", nil},
		{"control", "options", 1001}, {"control", "label_chars", 0}, {"control", "value_bytes", -1},
		{"control", "text_chars", 0}, {"control", "text_chars", "2000"}, {"control", "guard_frames", 0},
		{"control", "guard_frames", 1001}, {"control", "guard_roots", nil}, {"control", "guard_roots", 1001},
		{"words", "", nil}, {"words", "closing", nil}, {"words", "closing", ""}, {"words", "closing", 4},
		{"words", "closing", strings.Repeat("x", browser.MaxHoldWordsBytes+1)}, {"words", "tabs", nil},
		{"words", "opened", ""}, {"words", "closed", 4}, {"words", "more", "And more tabs."},
		{"words", "more", "%d and %d more tabs."},
	}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		box := boxhelpertest.Start(t, env, boxhelpertest.Options{})
		probe := box.Probe(t)
		type answer struct {
			OK      bool   `json:"ok"`
			Refused string `json:"refused"`
		}
		var read answer
		probe.Do(map[string]any{"op": "config_read"}, &read)
		if !read.OK {
			t.Fatalf("the engine's own config.json was refused: %s", read.Refused)
		}
		engine := box.Config(t)
		for _, c := range cases {
			box.SetConfig(t, engine)
			config := box.Config(t)
			named := c.block
			if c.key == "" {
				delete(config, c.block)
			} else {
				named += "." + c.key
				block := config[c.block].(map[string]any)
				if c.value == nil {
					delete(block, c.key)
				} else {
					block[c.key] = c.value
				}
			}
			box.SetConfig(t, config)
			read := answer{}
			probe.Do(map[string]any{"op": "config_read"}, &read)
			if read.OK || !strings.Contains(read.Refused, " has "+named+" ") {
				t.Errorf("config.json with %s %v was answered %+v, want it refused naming %s", named, c.value, read, named)
			}
		}
		box.SetConfig(t, engine)
	})
}
