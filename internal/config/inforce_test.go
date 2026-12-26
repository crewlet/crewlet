package config

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// inForce is what a node with text in its file runs with, by path, where over gives what flags names.
func inForce(t *testing.T, text string, r *Resolver, flags FlagSettings, over func(*Bootstrap) error) map[string]SettingInForce {
	t.Helper()
	rows, err := InForce([]byte(text), r, flags, over)
	if err != nil {
		t.Fatal(err)
	}
	out, last := map[string]SettingInForce{}, ""
	for _, row := range rows {
		if row.Path <= last {
			t.Errorf("%s comes after %s", row.Path, last)
		}
		if !row.From.Valid() {
			t.Errorf("%s is given by %q", row.Path, row.From)
		}
		out[row.Path], last = row, row.Path
	}
	return out
}

func nothingOver(*Bootstrap) error { return nil }

// WHAT A NODE RUNS WITH SAYS WHAT GIVES IT: a flag before the file, the file before this build's default, and
// a ${VAR} by what it stands for. A credential is masked. What is empty is there where the file empties it, and
// not where nobody says anything of it.
//
// Mutations: name the file where a flag gives it; leave a reference as it is written; leave a default out, or
// what the file empties; show a credential.
func TestWhatANodeRunsWithSaysWhatGivesIt(t *testing.T) {
	t.Parallel()
	text := strings.Replace(nodeText, "    - {id: k1", "    # The first.\n    - {id: k1", 1)
	text = strings.Replace(text, "  max_concurrent: 0x10\n", "  max_concurrent: 0\n  boxes: {}\n", 1)
	text = strings.Replace(text, "  stderr: yes\n", "", 1)
	got := inForce(t, text, nodeEnv(t), FlagSettings{"node.roles": "-roles", "logging.file": "-log-file"},
		func(b *Bootstrap) error {
			b.Node.Roles, b.Logging.File = []string{"seats", "workers"}, LogFile{}
			return nil
		})
	tokens := []any{
		map[string]any{"id": "ops", "token": Redacted, "grants": []any{"admin"}},
		map[string]any{"id": "ci-pipeline", "token": Redacted, "grants": []any{"worklet"}},
	}
	want := map[string]SettingInForce{
		"node.id":               {Value: "0123", From: FromFile},
		"node.roles":            {Value: []any{"seats", "workers"}, From: FromFlag, By: "-roles"},
		"node.labels":           {Value: map[string]any{"zone": "1", "tier": "gold"}, From: FromFile},
		"node.max_concurrent":   {Value: int64(0), From: FromFile},
		"store.path":            {Value: "/srv/crewlet@prod/crewlet.db", From: FromFile},
		"stream.store_dir":      {Value: "/srv/crewlet@prod/stream", From: FromFile},
		"stream.type":           {Value: "embedded", From: FromDefault},
		"stream.replicas":       {Value: int64(1), From: FromDefault},
		"coordination.type":     {Value: "local", From: FromDefault},
		"api.host":              {Value: DefaultAPIHost, From: FromDefault},
		"api.port":              {Value: int64(8443), From: FromFile},
		"api.external_url":      {Value: "https://crewlet.example.com", From: FromFile},
		"api.auth.admin":        {Value: "serve", From: FromFile},
		"api.auth.tokens":       {Value: tokens, From: FromFile},
		"secrets.active_key_id": {Value: "k1", From: FromFile},
		"secrets.keys":          {Value: []any{map[string]any{"id": "k1", "material": Redacted}}, From: FromFile},
		"logging.level":         {Value: "info", From: FromFile},
		"logging.file.path":     {Value: "", From: FromFlag, By: "-log-file"},
	}
	for path, row := range want {
		row.Path = path
		if !reflect.DeepEqual(got[path], row) {
			t.Errorf("runs with %+v, want %+v", got[path], row)
		}
	}
	for path, row := range got {
		if _, ours := want[path]; !ours {
			t.Errorf("runs with %+v, which nobody gives", row)
		}
	}
}

// A NODE THAT ITS FILE GIVES NO ID goes by what its environment calls it, or this build does.
//
// Mutation: call the variable's a default, or leave the id out.
func TestTheIDInForceSaysWhereItIsFrom(t *testing.T) {
	t.Parallel()
	text := strings.Replace(nodeText, "  id: 0123\n", "", 1)
	for _, tc := range []struct {
		env  *Resolver
		want SettingInForce
	}{
		{nodeEnv(t), SettingInForce{Path: "node.id", Value: DefaultNodeID, From: FromDefault}},
		{nodeEnv(t).Ahead(MapSource{NodeIDEnvVar: " node-7 "}),
			SettingInForce{Path: "node.id", Value: "node-7", From: FromEnvironment, By: NodeIDEnvVar}},
	} {
		if got := inForce(t, text, tc.env, nil, nothingOver)["node.id"]; got != tc.want {
			t.Errorf("goes by %+v, want %+v", got, tc.want)
		}
	}
}

// WHAT A NODE COULDN'T START WITH HAS NOTHING IN FORCE, whether the file is wrong or a flag over it.
func TestAFileNobodyStartsWithHasNothingInForce(t *testing.T) {
	t.Parallel()
	no := errors.New("no")
	for name, tc := range map[string]struct {
		text string
		over func(*Bootstrap) error
	}{
		"not YAML":      {"node: [", nothingOver},
		"a wrong value": {strings.Replace(nodeText, "admin: serve", "admin: maybe", 1), nothingOver},
		"a wrong flag":  {nodeText, func(*Bootstrap) error { return no }},
	} {
		if rows, err := InForce([]byte(tc.text), nodeEnv(t), nil, tc.over); err == nil || rows != nil {
			t.Errorf("%s: %d settings in force (%v), want none", name, len(rows), err)
		}
	}
}

// THE TOOL THAT WRITES THE FILE IS A NAME, and one that could break the line it is said in is refused.
//
// Mutations: take any text; count bytes.
func TestWhatManagesANodesFileIsAName(t *testing.T) {
	t.Parallel()
	for name, wrong := range map[string]bool{"": false, "crewlet-operator": false, "Ansible (site.yml)": false,
		strings.Repeat("ä", 64): false, strings.Repeat("a", 65): true, "ansible\nnow": true, "a\u202eb": true} {
		b := DefaultBootstrap()
		b.Node.ManagedBy = name
		if err := b.Node.validate(field("node")); (err != nil) != wrong {
			t.Errorf("managed by %q: %v", name, err)
		}
	}
}
