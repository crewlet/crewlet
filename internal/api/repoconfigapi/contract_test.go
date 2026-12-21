package repoconfigapi_test

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
)

// THE TRUST SCREENS READ WHAT THE ROUTES SEND. Settings › Access's Repository
// configs and a seat's section of the same name declare the listing, one trust,
// its roots and a revoke's answer in `dashboard/src/contract/repoConfig.ts`;
// each is held here, both ways, to what the routes write: every member sent,
// required only where every answer carries it, and nothing sent undeclared.
// A trust whose seat said no commit, branch or reason is listed beside one that
// did, so those three must be optional. Mutation: declare `reason` required,
// or drop `version` from the declaration, and this is red.
func TestTheTrustScreensReadWhatTheRoutesSend(t *testing.T) {
	t.Parallel()
	seat := ctoSeat(t)
	full := trust(seat, "git:github.com/acme/web", digestOf('a'))
	bare := trust(seat, "git:github.com/acme/api", digestOf('b'))
	bare.Commit, bare.Branch, bare.Reason = "", "", ""
	h := surface(t, filed(t, full, bare), &audits{})

	status, listed, _ := call(t, h, admin(), http.MethodGet, "/setup/access/repo-config-trusts", nil)
	if status != http.StatusOK {
		t.Fatalf("the listing answered %d %v", status, listed)
	}
	trusts := rows(t, listed["trusts"])
	if len(trusts) != 2 {
		t.Fatalf("the listing carried %d trusts, want both", len(trusts))
	}
	var roots []map[string]any
	for _, tr := range trusts {
		roots = append(roots, rows(t, tr["roots"])...)
	}
	status, read, etag := call(t, h, admin(), http.MethodGet, path(full.Ref()), nil)
	if status != http.StatusOK {
		t.Fatalf("the read answered %d %v", status, read)
	}
	status, revoked, _ := call(t, h, admin(), http.MethodDelete, path(full.Ref()),
		map[string]string{"If-Match": etag})
	if status != http.StatusOK {
		t.Fatalf("the revoke answered %d %v", status, revoked)
	}
	holdDeclared(t, "RepoConfigTrustsAnswer", []map[string]any{listed})
	holdDeclared(t, "RepoConfigTrust", append(trusts, read, rows(t, revoked["revoked"])[0]))
	holdDeclared(t, "RepoConfigRoot", roots)
	holdDeclared(t, "RepoConfigRevokeAnswer", []map[string]any{revoked})
}

// holdDeclared holds the dashboard's interface iface to rows, both ways.
func holdDeclared(t *testing.T, iface string, rows []map[string]any) {
	t.Helper()
	members, err := clientsource.Interface(clientsource.Tree(t), iface)
	if err != nil {
		t.Fatalf("%v: this gate cannot run without the dashboard's declaration", err)
	}
	required := map[string]bool{}
	for _, m := range members {
		required[m.Name] = !m.Optional
	}
	sent := map[string]bool{}
	for _, row := range rows {
		for key := range row {
			sent[key] = true
		}
	}
	for _, field := range slices.Sorted(maps.Keys(required)) {
		if !sent[field] {
			t.Errorf("%s declares %s and no answer sends it", iface, field)
			continue
		}
		for _, row := range rows {
			if _, ok := row[field]; required[field] && !ok {
				t.Errorf("%s declares %s required and an answer leaves it out: %v", iface, field, row)
			}
		}
	}
	for _, field := range slices.Sorted(maps.Keys(sent)) {
		if _, ok := required[field]; !ok {
			t.Errorf("the routes send %s on a %s and the dashboard does not declare it", field, iface)
		}
	}
	for _, field := range slices.Sorted(maps.Keys(required)) {
		if !required[field] && allCarry(rows, field) {
			t.Errorf("%s declares %s optional and every answer carries it: is the case "+
				"leaving it out still listed?", iface, field)
		}
	}
}

// allCarry reports whether every row carries field.
func allCarry(rows []map[string]any, field string) bool {
	return !slices.ContainsFunc(rows, func(r map[string]any) bool { _, ok := r[field]; return !ok })
}

// rows is a JSON object or list of objects as rows.
func rows(t *testing.T, v any) []map[string]any {
	t.Helper()
	switch v := v.(type) {
	case map[string]any:
		return []map[string]any{v}
	case []any:
		out := make([]map[string]any, 0, len(v))
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				t.Fatalf("a list item is %T, not an object", item)
			}
			out = append(out, m)
		}
		return out
	}
	t.Fatalf("%T is not an object or a list of them", v)
	return nil
}
