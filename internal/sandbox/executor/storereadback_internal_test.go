package executor

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/store"
)

// typedPassword is a value a key names, which the engine's own reading of the
// file leaves to the child ([checkRebuilt]).
const typedPassword = "password: Zz9Kq7Wm3Xv5Tn1R"

// rebuiltCopy is a store made by stmts and its rebuild, run and its copy open.
func rebuiltCopy(t *testing.T, stmts ...string) *rebuild {
	t.Helper()
	return rebuiltCopyOf(t, "", nil, stmts...)
}

// rebuiltCopyOf is [rebuiltCopy] of a store that insert, where one is named, puts
// args into after stmts.
func rebuiltCopyOf(t *testing.T, insert string, args []any, stmts ...string) *rebuild {
	t.Helper()
	ctx := t.Context()
	e := &asideStore{name: "x.db", dir: t.TempDir()}
	src, err := store.CreateForeign(ctx, e.storePath())
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range stmts {
		if _, err = src.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if insert != "" {
		if _, err = src.ExecContext(ctx, insert, args...); err != nil {
			t.Fatalf("%s: %v", insert, err)
		}
	}
	if err = src.Close(); err != nil {
		t.Fatal(err)
	}
	from, err := store.OpenForeign(ctx, e.storePath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = from.Close() })
	to, err := store.CreateForeign(ctx, e.copyPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = to.Close() })
	pageSize, err := readStoreHeader(e.name, e.storePath())
	if err != nil {
		t.Fatal(err)
	}
	r := &rebuild{e: e, from: from, to: to, s: newScrubber([]string{storeValue}), room: 1 << 30,
		marks: &storeMarkers{of: map[string]int{}}, buffers: redact.NewStageBuffers(1)}
	if err = r.run(ctx, pageSize); err != nil {
		t.Fatalf("the rebuild: %v", err)
	}
	return r
}

// A COPY THAT HOLDS A VALUE ITS SCRUB DID NOT WRITE IS REFUSED, wherever the value
// stands: a name or a text of the schema's, or a text or a blob in a column of any
// type. A MARKER'S FORM SHIELDS NOTHING: a text that holds one of its own in front
// of a secret is refused as any other. What the scrub leaves as it is passes,
// whoever wrote it.
//
// Mutation: skip the schema, the blobs or every table but the first, pass a value
// that begins as a marker does, or answer clean for each value, and a case fails.
func TestACopyIsRefusedForAValueItsScrubDidNotWrite(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		plant   string
		args    []any
		refused bool
	}{
		"a table's name":         {`CREATE TABLE "` + typedPassword + `"(a)`, nil, true},
		"a column's name":        {`CREATE TABLE p("` + typedPassword + `")`, nil, true},
		"a column's default":     {`CREATE TABLE p(a TEXT DEFAULT '` + typedPassword + `')`, nil, true},
		"an index's condition":   {`CREATE INDEX p ON last(a) WHERE a = '` + typedPassword + `'`, nil, true},
		"a view's text":          {`CREATE VIEW p AS SELECT '` + typedPassword + `' AS a`, nil, true},
		"a trigger's text":       {`CREATE TRIGGER p AFTER INSERT ON last BEGIN DELETE FROM t WHERE a = '` + typedPassword + `'; END`, nil, true},
		"a text":                 {"INSERT INTO last(a) VALUES (?)", []any{typedPassword}, true},
		"a text among integers":  {"INSERT INTO last(i) VALUES (?)", []any{typedPassword}, true},
		"a text among reals":     {"INSERT INTO last(r) VALUES (?)", []any{typedPassword}, true},
		"a text among blobs":     {"INSERT INTO last(b) VALUES (?)", []any{typedPassword}, true},
		"a blob":                 {"INSERT INTO last(b) VALUES (?)", []any{[]byte(typedPassword)}, true},
		"a message":              {"INSERT INTO last(b) VALUES (?)", []any{[]byte(number(1, 1) + held(2, typedPassword))}, true},
		"a value handed in":      {"INSERT INTO last(a) VALUES (?)", []any{"it is " + storeValue}, true},
		"behind a marker's form": {"INSERT INTO last(a) VALUES (?)", []any{"password: [r1]hunter2hunter2"}, true},
		"behind a marker":        {"INSERT INTO last(a) VALUES (?)", []any{"[r1]****** " + typedPassword}, true},
		"plain words":            {"INSERT INTO last(a) VALUES (?)", []any{"no secret in them"}, false},
		"a number and a null":    {"INSERT INTO last(i, r) VALUES (7, NULL)", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := rebuiltCopy(t, "CREATE TABLE t(a TEXT)", "CREATE TABLE last(a TEXT, i INTEGER, r REAL, b BLOB)",
				"INSERT INTO t VALUES ('kept')")
			if _, err := r.to.ExecContext(t.Context(), c.plant, c.args...); err != nil {
				t.Fatalf("planting it: %v", err)
			}
			err := r.readBack(t.Context())
			if (err != nil) != c.refused {
				t.Fatalf("the copy read back answered %v, want refused %v", err, c.refused)
			}
			if err != nil && strings.Contains(err.Error(), "Zz9Kq7Wm3Xv5Tn1R") {
				t.Errorf("the refusal holds the value: %v", err)
			}
		})
	}
}

// A VALUE OF A TYPE THE DRIVER IS NOT KNOWN TO HAND OVER REFUSES THE COPY: nothing
// has looked into it.
//
// Mutation: pass every type the check does not know.
func TestACopyIsRefusedForAValueOfNoKnownType(t *testing.T) {
	t.Parallel()
	r := rebuiltCopy(t, "CREATE TABLE t(a TEXT)")
	for name, c := range map[string]struct {
		v     any
		clean bool
	}{
		"no value":  {nil, true},
		"a number":  {int64(7), true},
		"a real":    {1.5, true},
		"a time":    {time.Unix(0, 0), false},
		"a boolean": {true, false},
	} {
		if got, err := r.clean(t.Context(), c.v); err != nil || got != c.clean {
			t.Errorf("%s: clean %v (%v), want %v", name, got, err, c.clean)
		}
	}
}

// A KEY AND ITS VALUE IN NEIGHBOURING COLUMNS ARE TAKEN OUT TOGETHER, text or blob:
// the value is starred at its own length, the key and every other column kept, and
// the store saved again is as it was. Words beside a text that ends in no key are
// kept, and so is a number.
//
// Mutation: read each value by itself; read it with the whole of the one before it
// in front; or star the key's own length of it.
func TestAKeyAndItsValueInNeighbouringColumnsAreTakenOutTogether(t *testing.T) {
	t.Parallel()
	const password, aws = "Zz9Kq7Wm3Xv5Tn1R", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYzz9Kq7Wm3X"
	for name, c := range map[string]struct {
		key, value any
		kept       bool // the value is
	}{
		"password:":              {"password:", password, false},
		"password=":              {"the password=", password, false},
		"a prompt's line":        {"Enter password:\n", password, false},
		"a JSON object's":        {`{"user":"dev","password":`, `"` + password + `"}`, false},
		"an AWS profile's":       {"aws_secret_access_key = ", aws, false},
		"an AWS variable's":      {"export AWS_SECRET_ACCESS_KEY=", aws, false},
		"an AWS session's":       {`"SessionToken": `, aws, false},
		"two blobs":              {[]byte("password:"), []byte(password), false},
		"a text and a blob":      {"password:", []byte(password), false},
		"a key further back":     {"the password is set", "plain words", true},
		"a key's word in a word": {"done: ", "plain words", true},
		"a number":               {"password:", int64(1234567890), true},
		"a key with its value":   {"password: " + password, "plain words", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := rebuiltCopyOf(t, "INSERT INTO t VALUES (?, ?, ?)", []any{c.key, c.value, "the next column"}, "CREATE TABLE t(a, b, c)")
			var key, value, next any
			if err := r.to.QueryRowContext(t.Context(), "SELECT a, b, c FROM t").Scan(&key, &value, &next); err != nil {
				t.Fatal(err)
			}
			own := strings.Contains(fmt.Sprint(c.key), password) // the key's column has the value
			if (fmt.Sprint(key) != fmt.Sprint(c.key)) != own || fmt.Sprint(next) != "the next column" {
				t.Errorf("the columns beside it are %q and %q, want them kept but for a value of their own", key, next)
			}
			if kept := fmt.Sprint(value) == fmt.Sprint(c.value); kept != c.kept {
				t.Fatalf("the value is %q, want kept %v", value, c.kept)
			}
			if c.kept {
				return
			}
			was, now := fmt.Sprintf("%s", c.value), fmt.Sprintf("%s", value)
			if len(was) != len(now) || strings.Contains(now, was[2:len(was)-2]) {
				t.Errorf("the value is %q, want it starred at its %d bytes", now, len(was))
			}
			again := rebuiltCopyOf(t, "INSERT INTO t VALUES (?, ?, ?)", []any{key, value, next}, "CREATE TABLE t(a, b, c)")
			var second any
			if err := again.to.QueryRowContext(t.Context(), "SELECT b FROM t").Scan(&second); err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprintf("%s", second); got != now {
				t.Errorf("saved again it is %q, want %q", got, now)
			}
		})
	}
}

// WHAT THE SCRUB WROTE IS KEPT AS IT WROTE IT, one a second scrub would change
// too: a password's marker is read on over the token's beside it. So is a store
// whose text ends in a password's name, in a cell of its own or at a message's
// end, whatever its file holds next, and a schema whose own text was scrubbed. The
// whole rebuild runs, its child and the engine's check with it.
//
// Mutation: scrub what the scrub wrote again, or read the file's bytes for a value
// a key names, and a store is refused.
func TestAStoreIsKeptWhoseScrubbedValuesReadAsSecretsAgain(t *testing.T) {
	t.Parallel()
	beside := held(1, "password: dK8yFgN1b3jQ4e6m") + held(20, "\x00\x01ASIA", "DK8YFGN1B3JQ4E6M") + held(2, "id")
	once, _ := scrubbedBlob(t, beside)
	if again, _ := scrubbedBlob(t, once); again == once {
		t.Fatalf("%q scrubbed again is as it was, so the case shows nothing", once)
	}
	asks := "now type your password:"
	e := &asideStore{name: "x.db", dir: t.TempDir()}
	src, err := store.CreateForeign(t.Context(), e.storePath())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		stmt string
		args []any
	}{
		{"CREATE TABLE t(a TEXT DEFAULT 'ASIA" + "DK8YFGN1B3JQ4E6M', b BLOB, c TEXT)", nil},
		{"INSERT INTO t VALUES (?, ?, ?)", []any{asks, []byte(beside), asks}},
		{"INSERT INTO t VALUES (?, ?, ?)", []any{asks, []byte(number(1, 1) + held(1, asks) + held(8, asks)), "the next words of a record"}},
		{"INSERT INTO t VALUES (?, ?, ?)", []any{"password: [r1]hunter2hunter2", nil, asks}},
	} {
		if _, err = src.ExecContext(t.Context(), c.stmt, c.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err = errors.Join(store.Checkpoint(t.Context(), src, e.storePath()), src.Close()); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(e.storePath())
	if err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(t, openStore(t, rebuiltOnce(t, body)), "t")
	if len(rows) != 3 {
		t.Fatalf("the rebuilt store holds %d rows, want 3", len(rows))
	}
	for i, row := range rows[:2] {
		if row[1] != asks {
			t.Errorf("row %d holds %q, want %q", i+1, row[1], asks)
		}
	}
	// The markers' numbers are the store's own, so they are left out.
	unnumbered := regexp.MustCompile(`\[r[0-9]+\]`)
	if got, _ := rows[0][2].([]byte); unnumbered.ReplaceAllString(string(got), "") != unnumbered.ReplaceAllString(once, "") {
		t.Errorf("the message is %q, want it as one scrub leaves it: %q", got, once)
	}
	if got, _ := rows[2][1].(string); strings.Contains(got, "hunter2") {
		t.Errorf("a password behind a marker's form is left: %q", got)
	}
}
