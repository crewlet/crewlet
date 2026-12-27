package clientsource_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
)

// tree writes a dashboard-shaped directory: each entry is a path under it and
// the source at that path.
func tree(t *testing.T, files map[string]string) *clientsource.Source {
	t.Helper()
	root := t.TempDir()
	for path, source := range files {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return clientsource.At(root)
}

// A SOURCE IS READ ONCE, HOWEVER MANY READERS ASK AND HOWEVER MANY AT ONCE:
// the table's gate asks a declaration a row, and reading the dashboard for
// each took it minutes. So a file written after the first reader's call
// changes no later answer, and one that does not scan fails every reader with
// the one error; opened again, the directory answers what it holds now.
//
// Mutation: read the directory at each call, and the rewritten file answers.
func TestASourceIsReadOnce(t *testing.T) {
	t.Parallel()
	const callers = 8
	for _, tc := range []struct {
		name, first, then string
		scans             bool
	}{
		{"a file that scans", `const CATEGORIES = ["one"];`, `const CATEGORIES = ["two"];`, true},
		{"a file that does not", `const CATEGORIES = ["closed`, `const CATEGORIES = ["two"];`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := tree(t, map[string]string{"routes/Once.tsx": tc.first})
			read := func(from *clientsource.Source) (string, error) {
				body, err := clientsource.Literal(from, "CATEGORIES")
				return strings.Join(clientsource.Strings(body), " "), err
			}
			hold := func(when string) {
				var wg sync.WaitGroup
				for range callers {
					wg.Go(func() {
						got, err := read(src)
						if tc.scans && (err != nil || got != "one") || !tc.scans && err == nil {
							t.Errorf("%s: read %q, %v, want what the directory held at the first read",
								when, got, err)
						}
					})
				}
				wg.Wait()
			}
			hold("asked at once")
			path := filepath.Join(src.Dir(), "routes", "Once.tsx")
			if err := os.WriteFile(path, []byte(tc.then), 0o600); err != nil {
				t.Fatal(err)
			}
			hold("after the file changed")
			if got, err := read(clientsource.At(src.Dir())); err != nil || got != "two" {
				t.Errorf("opened again: read %q, %v, want what the directory holds now", got, err)
			}
		})
	}
}

// literalStrings is the strings of the one CATEGORIES literal in a tree
// holding `source` as one screen.
func literalStrings(t *testing.T, path, source string) []string {
	t.Helper()
	body, err := clientsource.Literal(tree(t, map[string]string{path: source}), "CATEGORIES")
	if err != nil {
		t.Fatalf("Literal: %v", err)
	}
	return clientsource.Strings(body)
}

// A LITERAL IS THE SAME WHATEVER THE LAYOUT.
//
// Every reader this replaced was a regular expression shaped like prettier's
// output — a list ending at `] as const`, a key at two spaces of indent — and
// a formatter change, a longer entry or a comment was enough to make one match
// less and report a pass over a shorter list. The same declaration on one line
// or many, exported or not, annotated or not, quoted either way, with or
// without a trailing comma and a semicolon, built through a constructor, and
// with comments between its members, reads as the same two strings.
func TestALiteralIsTheSameWhateverTheLayout(t *testing.T) {
	t.Parallel()
	layouts := map[string]string{
		"one line":     `const CATEGORIES = ["task", "system"] as const;`,
		"one per line": "export const CATEGORIES = [\n  \"task\",\n  \"system\",\n] as const;\n",
		"single quotes, no semicolon": "const CATEGORIES = ['task', 'system']\n" +
			"export const OTHER = 1\n",
		"annotated": "export const CATEGORIES: readonly (\"task\" | \"x\")[] = [\"task\", \"system\"];",
		"a constructor": "export const CATEGORIES: ReadonlySet<string> = new Set<string>([\n" +
			"  \"task\", \"system\"]);",
		"commented": "const CATEGORIES = [\n  // the work tracker's own rows\n  \"task\", /* and */\n" +
			"  \"system\" // the engine's\n] as const",
		"a template":        "const CATEGORIES = [`task`, \"sys\\u0074em\"] satisfies string[];",
		"no space anywhere": `const CATEGORIES:string[]=["task","system"]`,
	}
	for name, source := range layouts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := literalStrings(t, "routes/activity/Activity.tsx", source)
			if !slices.Equal(got, []string{"task", "system"}) {
				t.Errorf("strings = %q, want [task system]", got)
			}
		})
	}
}

// A BRACKET IN A STRING OR A COMMENT DOES NOT CLOSE THE LITERAL, AND A QUOTE
// IN A COMMENT DOES NOT OPEN A MEMBER.
//
// A pattern ending at the first `]` stops inside a string holding one and
// reads a shorter list; a pattern pulling every quoted run out of the body
// reads a word a comment quotes as a member. Both are the silent narrowing —
// or widening — a gate over the list cannot see.
func TestABracketInAStringOrCommentDoesNotCloseTheLiteral(t *testing.T) {
	t.Parallel()
	got := literalStrings(t, "routes/activity/Activity.tsx",
		"const CATEGORIES = [\n"+
			"  \"a]\", /* ] as const; */ \"b\",\n"+
			"  // \"chore\" left with the retired types ]\n"+
			"  'c\\'s]', `d]`,\n"+
			"] as const;\n"+
			"const NEXT = [\"not\", \"in\", \"it\"];\n")
	if want := []string{"a]", "b", "c's]", "d]"}; !slices.Equal(got, want) {
		t.Errorf("strings = %q, want %q", got, want)
	}
}

// JSX PROSE AND A REGULAR EXPRESSION ARE NOT CODE.
//
// Both are real in this tree and both undo a quote-counting scan: a sentence
// of JSX text says "the company's sealed credentials", and a regular
// expression's class holds a brace or a quote (`/^\}/`). Read as code, the
// apostrophe opens a string that runs to the next one and the brace
// unbalances everything after it — so a declaration after either is missed,
// or a phrase inside one is taken for a declaration. The same goes for the
// escapes a TAGGED template may carry and a string may not (`String.raw` over
// `\users`), which are text there rather than a file that fails to scan.
func TestJSXProseAndARegularExpressionAreNotCode(t *testing.T) {
	t.Parallel()
	source := `import { type ReactNode } from "react";

const tidy = (s: string) => s.replace(/^\}/, "").replace(/["'{[]+/g, "-") / 2;
const PATH = String.raw` + "`C:\\users\\x{[\\d+\\]`" + `;

export function Screen<T extends string>(props: { lens: T }): ReactNode {
  const pick = <K,>(value: K) => value;
  const both = <A extends string>(value: A) => value;
  const wrapped = <B extends
    string>(value: B) => value;
  if (props.lens.length < 3 && tidy("x") > 1) return null;
  return (
    <section aria-label="the company's log" data-x='it"s'>
      <Segmented<Lens> value={pick("a")} render={() => <b>it's {"}"}</b>} />
      <>
        The company's sealed credentials — const CATEGORIES = ["prose"] as const;
        {/* a comment's apostrophe: don't */}
        {items.map((item) => (
          <Row key={item.id} note={` + "`${item.name}'s`" + `} />
        ))}
      </>
    </section>
  );
}

const CATEGORIES = ["task", "system"] as const;
`
	got := literalStrings(t, "routes/activity/Activity.tsx", source)
	if !slices.Equal(got, []string{"task", "system"}) {
		t.Errorf("strings = %q, want the one declaration after the markup", got)
	}
}

// A NON-NULL ASSERTION BEFORE A DIVISION IS NOT A REGULAR EXPRESSION.
//
// `ahead! / 86_400` is TypeScript's postfix `!` on a value, then a division;
// read as the prefix `!` it opened a regular expression that never closed, and
// every gate in the engine refused the whole tree over one line of the Inbox.
// A prefix `!` before a regular expression still opens one.
func TestANonNullAssertionBeforeADivisionIsNotARegex(t *testing.T) {
	t.Parallel()
	source := `const days = (ahead?: number) => Math.round(ahead! / 86_400);
const first = (rows: number[]) => rows[0]! / 2 + f()! / 3;
const quoted = (s: string) => !/^"/.test(s);
const CATEGORIES = ["task", "system"] as const;
`
	got := literalStrings(t, "routes/inbox/NoticeActions.tsx", source)
	if !slices.Equal(got, []string{"task", "system"}) {
		t.Errorf("strings = %q, want the one declaration after the divisions", got)
	}
}

// A GENERIC FUNCTION'S TYPE PARAMETERS ARE NOT AN ELEMENT.
//
// A `.tsx` file may write a generic function TYPE as `<M>() => Promise<M>` —
// a type position holds no JSX — and a call's type arguments may name a
// module's type (`importOriginal<typeof import("…")>()`). The first was read
// as an element `<M>` whose children ran into the second, which ended as
// "unexpected '(' inside a JSX tag", and every gate in the engine refused the
// whole tree over the test helper that wraps a mocked module. A `<b>` whose
// text merely opens with a parenthesis is still an element: its apostrophe,
// read as code, would open a string that never closes.
func TestAGenericFunctionTypeIsNotAnElement(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]string{
		"an annotated parameter": `export async function countingGrid(
  importOriginal: <M>() => Promise<M>,
): Promise<typeof import("~/app/frame/DataGrid.tsx")> {
  return importOriginal();
}
`,
		"a call's type arguments": `export async function load(importOriginal: Loader) {
  const real = await importOriginal<typeof import("~/app/frame/DataGrid.tsx")>();
  return real;
}
`,
		"a type alias": "type Load = <M>(at: string, why: \")\") => M;\n" +
			"type Spaced = < M >\n  (\n    at: string,\n  ) =>\n  M;\n",
		"an element whose text opens with a parenthesis": `export function Note(): ReactNode {
  return <b>(it's optional)</b>;
}
`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := literalStrings(t, "test/rowsDrawn.tsx",
				source+"const CATEGORIES = [\"task\", \"system\"] as const;\n")
			if !slices.Equal(got, []string{"task", "system"}) {
				t.Errorf("strings = %q, want the one declaration after the function", got)
			}
		})
	}
}

// TWO DECLARATIONS IN ONE FILE ARE TWO.
//
// The walk once matched once per FILE and appended one entry for each, so it
// counted files, and a second declaration beside the first — a `const
// CATEGORIES = [...] as const` at block scope inside a component, which is
// legal TypeScript — passed the gate unseen. The gate then validated the
// module-scope list while the screen rendered the other one, which is exactly
// the silent drift this package exists to report.
func TestASecondDeclarationInTheSameFileIsTwo(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"routes/activity/Activity.tsx": "const CATEGORIES = [\"task\", \"system\"] as const;\n" +
			"export function Activity() {\n" +
			"  const CATEGORIES = [\"task\", \"chore\"] as const;\n" +
			"  return <ul>{CATEGORIES.map((c) => <li key={c}>{c}</li>)}</ul>;\n" +
			"}\n",
	})
	_, err := clientsource.Literal(root, "CATEGORIES")
	if err == nil {
		t.Fatal("two declarations in one file passed the gate")
	}
	// NAMING HOW MANY AND WHERE, because the remedy differs: none means the
	// gate certifies nothing, and more than one means a copy has to go.
	for _, want := range []string{"2 declarations", "Activity.tsx:1", "Activity.tsx:3"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to name %q", err, want)
		}
	}
}

// A NEIGHBOUR IS ANOTHER DECLARATION, AND SO IS A NAME THAT CONTAINS THE NAME.
//
// The wake reasons' `PHRASES` has a neighbour of the same SHAPE, the Inbox's
// `CONDITION_PILLS` (words keyed by a state, not reasons), so a reader matching
// by shape rather than name would read two tables where there is one.
//
// The fixture also holds two names that CONTAIN the name asked for,
// `WAKE_PHRASES` and `PHRASES_SHOWN`: a regular expression over a head is one
// missing word boundary from reading either as a second copy. Names are read
// as TOKENS here, so neither is a copy, and neither is the copy.
func TestANameThatContainsTheNameIsAnotherDeclaration(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"contract/reasons.ts": "export const PHRASES = {\n" +
			"  mention: { short: \"Mentioned\" },\n" +
			"  asked: { short: \"Asked\" },\n" +
			"};\n",
		"routes/inbox/model.ts": "export const CONDITION_PILLS = {\n" +
			"  run: \"Run waiting\",\n" +
			"  seat: \"Seat stopped\",\n" +
			"};\n" +
			"export const WAKE_PHRASES = { assigned: \"Assigned\" };\n" +
			"export const PHRASES_SHOWN = [\"answered\"] as const;\n",
	})
	body, err := clientsource.Literal(root, "PHRASES")
	if err != nil {
		t.Fatalf("a neighbour, or a name containing PHRASES, was read as a copy of it: %v", err)
	}
	got, err := clientsource.Keys(body)
	if err != nil {
		t.Fatalf("PHRASES' keys: %v", err)
	}
	if !slices.Equal(got, []string{"mention", "asked"}) {
		t.Errorf("PHRASES read as %v, want the one declaration named exactly that", got)
	}
}

// AND TWO FILES ARE TOO — the failure that was always reported, kept so the
// count is over declarations in both arrangements rather than over one.
func TestASecondDeclarationInAnotherFileIsTwo(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"routes/activity/Activity.tsx": "const CATEGORIES = [\"task\"] as const;\n",
		"routes/inbox/Inbox.tsx":       "export const CATEGORIES = [\"system\"];\n",
	})
	if _, err := clientsource.Literal(root, "CATEGORIES"); err == nil {
		t.Fatal("two files declaring it passed the gate")
	}
}

// A NESTED CHECKOUT'S COPY IS NOT A SECOND DECLARATION.
//
// A worktree or a clone inside the tree carries every file here at some
// other commit, so read as this tree's it would put the constant in two
// places and fail a gate on a tree holding one — or, once the constant had
// been deleted here, pass it on the stale copy. Which directories are this
// tree's is internal/sourcetree's rule, and the one walk every reader shares
// follows it: the copy's declaration, its calls and its exports are all
// unseen, and so is an npm install's.
func TestANestedCheckoutsCopyIsNotASecondDeclaration(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"routes/activity/Activity.tsx": "const CATEGORIES = [\"task\"] as const;\n" +
			"useQuery(\"events\");\n",
		"wt/.git": "gitdir: /elsewhere/.git/worktrees/wt\n",
		"wt/dashboard/src/routes/Activity.tsx": "export const CATEGORIES = [\"stale\"] as const;\n" +
			"useQuery(\"retired\");\n",
		"node_modules/kit/index.ts": "export const CATEGORIES = [\"vendored\"];\n",
	})
	body, err := clientsource.Literal(root, "CATEGORIES")
	if err != nil {
		t.Fatalf("Literal: %v", err)
	}
	if got := clientsource.Strings(body); !slices.Equal(got, []string{"task"}) {
		t.Errorf("strings = %q, want this tree's one", got)
	}
	calls, err := clientsource.Calls(root, "useQuery")
	if err != nil {
		t.Fatalf("Calls: %v", err)
	}
	if _, stale := calls["retired"]; stale || len(calls["events"]) != 1 {
		t.Errorf("calls = %v, want only this tree's one call to events", calls)
	}
	exported, err := clientsource.Exports(root)
	if err != nil {
		t.Fatalf("Exports: %v", err)
	}
	if len(exported) != 0 {
		t.Errorf("exports = %v, want none: the only exports are a nested "+
			"checkout's and an npm install's", exported)
	}
}

// NOTHING DECLARING IT IS AN ERROR, NOT AN EMPTY LIST.
//
// A gate comparing against an empty list certifies nothing and, in its
// subset direction, passes. So each reader refuses — including when the name
// is only USED, never declared, which is what an import of a type is.
func TestNoDeclarationIsAnErrorNotAnEmptyList(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"routes/activity/Activity.tsx": "import { type QueryErrorCode, type IntegrationRow } " +
			"from \"../protocol/types\";\n" +
			"const KINDS = [\"task\"] as const;\nconsole.log(CATEGORIES);\n" +
			"let x: QueryErrorCode = \"closed\"; x = CATEGORIES.type;\n",
	})
	// NAMING THAT NONE WAS FOUND, which is a different remedy from two.
	if _, err := clientsource.Literal(root, "CATEGORIES"); err == nil ||
		!strings.Contains(err.Error(), "0 declarations") {
		t.Errorf("err = %v, want a tree declaring no CATEGORIES refused as having none", err)
	}
	if _, err := clientsource.Union(root, "QueryErrorCode"); err == nil {
		t.Error("a tree only importing QueryErrorCode read as a union")
	}
	if _, err := clientsource.Interface(root, "IntegrationRow"); err == nil {
		t.Error("a tree only importing IntegrationRow read as an interface")
	}
}

// THE SUITES ARE NOT DECLARATIONS, and neither are the benchmarks.
//
// A case that quotes a constant to assert its shape would otherwise count as
// a second copy of it and fail every gate, and a call a test makes would
// count as a screen reading a query. A benchmark's cases are the same `test`
// under `vitest bench`, and ship no more than a suite's.
func TestTheSuitesAndBenchmarksAreNotDeclarations(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"routes/activity/Activity.tsx":       "const CATEGORIES = [\"task\", \"system\"] as const;\n",
		"routes/activity/Activity.test.tsx":  "const CATEGORIES = [\"task\"] as const;\nuseQuery(\"events\");\n",
		"routes/activity/Activity.bench.tsx": "const CATEGORIES = [\"bench\"] as const;\nuseQuery(\"events\");\n",
		"lib/range.ts":                       "export const SPANS = [1, 2];\n",
	})
	body, err := clientsource.Literal(root, "CATEGORIES")
	if err != nil {
		t.Fatalf("Literal: %v", err)
	}
	if got := clientsource.Strings(body); !slices.Equal(got, []string{"task", "system"}) {
		t.Errorf("strings = %q, want the screen's own two", got)
	}
	calls, err := clientsource.Calls(root, "useQuery")
	if err != nil {
		t.Fatalf("Calls: %v", err)
	}
	if len(calls) != 0 {
		t.Errorf("calls = %v, want none: the only ones are in a suite and a benchmark", calls)
	}
}

// AN OPTIONAL MEMBER IS OPTIONAL, AND A MEMBER IS A MEMBER HOWEVER IT WRAPS.
//
// The two halves of an interface are different contracts — a required member
// is required of every value, an optional one of none — so a gate needs to
// know which is which. And the reader this replaced took a member to be a line
// at two spaces of indent inside a `}` at column zero, so a type wrapped over
// several lines, a nested object and a one-line interface each read as
// something else.
func TestAnOptionalMemberIsOptional(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"protocol/types.ts": `export interface IntegrationRow {
  key: string;
  /** a doc comment: label?: not a member; */
  label?: string
  "quoted-name"?: number,
  readonly configured: boolean;
  readonly: boolean
  state:
    | "live"
    | "stale";
  nested: {
    inner?: string;
    deeper: { x: number };
  }
  handler?(event: { a: string }): void;
  generic: Map<string, Array<{ id: string }>>
  [key: string]: unknown;
  (event: string): void
  new (x: number): IntegrationRow
  get size(): number
  untyped
}
export interface Other { key: string }
`,
	})
	got, err := clientsource.Interface(root, "IntegrationRow")
	if err != nil {
		t.Fatalf("Interface: %v", err)
	}
	want := []clientsource.Member{
		{Name: "key"}, {Name: "label", Optional: true}, {Name: "quoted-name", Optional: true},
		{Name: "configured"}, {Name: "readonly"}, {Name: "state"}, {Name: "nested"},
		{Name: "handler", Optional: true}, {Name: "generic"}, {Name: "size"}, {Name: "untyped"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("members = %v, want %v", got, want)
	}
}

// A MEMBER THAT MAY BE NULL SAYS SO AT ITS TOP LEVEL. A gate that marshals a
// zero value refuses a null only where the declaration does not admit one, so
// a null inside a bracket, a method's result and a function's are not the
// member's own.
func TestANullableMemberIsNullable(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"protocol/types.ts": `export interface IntegrationRow {
  money: Money | null;
  wrapped:
    | Money
    | null
  later?: null | string
  list: Array<string | null>;
  row: { inner: string | null };
  read(): string | null
  call: () => string | null;
  plain: string
}
`,
	})
	got, err := clientsource.Interface(root, "IntegrationRow")
	if err != nil {
		t.Fatalf("Interface: %v", err)
	}
	want := []clientsource.Member{
		{Name: "money", Nullable: true}, {Name: "wrapped", Nullable: true},
		{Name: "later", Optional: true, Nullable: true}, {Name: "list"}, {Name: "row"},
		{Name: "read"}, {Name: "call"}, {Name: "plain"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("members = %v, want %v", got, want)
	}
}

// AN INTERFACE'S MEMBERS INCLUDE WHAT IT EXTENDS.
//
// A row type built on a shared base declares half its members elsewhere, and
// a gate over only the own half would certify an answer missing the other.
// What an `extends` with type arguments leaves is a type computation, so that
// is refused rather than guessed at.
func TestAnInterfaceReadsWhatItExtends(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"protocol/types.ts": "interface Bucket { tokens: number; calls?: number }\n" +
			"interface Named { name: string }\n" +
			"export interface IntegrationRow extends Bucket, Named { calls: number; key: string }\n" +
			"export interface IntegrationsAnswer extends Omit<Bucket, \"calls\"> { rows: string[] }\n",
	})
	got, err := clientsource.Interface(root, "IntegrationRow")
	if err != nil {
		t.Fatalf("Interface: %v", err)
	}
	want := []clientsource.Member{{Name: "tokens"}, {Name: "calls"}, {Name: "name"}, {Name: "key"}}
	if !slices.Equal(got, want) {
		t.Errorf("members = %v, want %v — the base's first, a redeclared one taking "+
			"the redeclaration's optionality", got, want)
	}
	if _, err := clientsource.Interface(root, "IntegrationsAnswer"); err == nil {
		t.Error("an interface extending Omit<…> read as though its members were known")
	}
}

// A UNION IGNORES ITS COMMENTS.
//
// The members' doc comments are prose: they quote words ("there is nothing")
// and carry semicolons of their own. The reader this replaced had to blank
// them before looking for the union's end, or a comment could end the union
// early or add a quoted word as a member.
func TestAUnionIgnoresItsComments(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"protocol/types.ts": `/** The codes. */
export type QueryErrorCode =
  | "unknown_query"
  /** The caller's fault; retrying sends "the same bad request" again. */
  | "bad_params" // and not "there is nothing";
  | 'timeout'
export type WorkViewShape = "list" | "board";
`,
	})
	got, err := clientsource.Union(root, "QueryErrorCode")
	if err != nil {
		t.Fatalf("Union: %v", err)
	}
	if want := []string{"unknown_query", "bad_params", "timeout"}; !slices.Equal(got, want) {
		t.Errorf("members = %q, want %q", got, want)
	}
	one, err := clientsource.Union(root, "WorkViewShape")
	if err != nil || !slices.Equal(one, []string{"list", "board"}) {
		t.Errorf("a one-line union = %q, %v", one, err)
	}
}

// A UNION THAT IS NOT ALL STRINGS IS REFUSED, not read as the strings it has.
func TestAUnionThatIsNotAllStringsIsRefused(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]string{
		"a type reference": `export type QueryErrorCode = "closed" | ClientCode;`,
		"an array suffix":  `export type QueryErrorCode = "closed" | "timeout"[];`,
		"a template":       "export type QueryErrorCode = \"closed\" | `x_${string}`;",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := tree(t, map[string]string{"protocol/types.ts": source})
			if got, err := clientsource.Union(root, "QueryErrorCode"); err == nil {
				t.Errorf("read as %q; want a refusal naming the member it cannot compare", got)
			}
		})
	}
}

// A QUOTED KEY IS A KEY, AND A VALUE IS NOT ONE.
//
// A key holding a dot cannot be written bare, so the first event type of that
// shape an object keys on arrives quoted — and a reader taking only the bare
// form, or taking every quoted string, reads it wrongly either way. The
// reader this replaced also needed each key at the start of its own line.
func TestAQuotedKeyIsAKey(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"lib/turnstory.ts": "export const ABSORBED: Record<string, string> = { agent_phase_started: " +
			"\"the phase card it opens\", \"turn.guard_breach\": 'the header: its own', " +
			"'prompt.size': `the ${'prompt'} line`, nested: { inner: \"x\", deeper: [\"y\"] }, " +
			"shorthand, method() { return { notAKey: 1 }; }, get read() { return 2; }, 3: \"n\" };",
	})
	body, err := clientsource.Literal(root, "ABSORBED")
	if err != nil {
		t.Fatalf("Literal: %v", err)
	}
	keys, err := clientsource.Keys(body)
	if err != nil {
		t.Fatalf("Keys: %v", err)
	}
	want := []string{"agent_phase_started", "turn.guard_breach", "prompt.size", "nested",
		"shorthand", "method", "read", "3"}
	if !slices.Equal(keys, want) {
		t.Errorf("keys = %q, want %q", keys, want)
	}
}

// FIELD READS A PROPERTY, NOT EVERY `name:` IN SIGHT.
//
// `kind: "x"` inside a conditional expression is a colon after a word, not a
// property; and a property whose value is not a string has no value to read.
func TestFieldReadsAPropertyNotEveryColon(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"lib/work.ts": "export const CHANGES = [\n" +
			"  { kind: \"created\", mark: \"add\" },\n" +
			"  { \"kind\": 'moved', mark: cond ? kind : \"not-a-kind\" },\n" +
			"  { kind: KIND_CONST, mark: \"x\" },\n" +
			"];",
	})
	body, err := clientsource.Literal(root, "CHANGES")
	if err != nil {
		t.Fatalf("Literal: %v", err)
	}
	if got := clientsource.Field(body, "kind"); !slices.Equal(got, []string{"created", "moved"}) {
		t.Errorf("kinds = %q, want [created moved]", got)
	}
}

// SCALARS READS A CONSTANT, NEVER PART OF AN EXPRESSION: a number, a flag and
// a string are read where each is the whole value, and `4.5 * 2` or a name is
// skipped, so a gate counting the values against the engine's rows fails on
// the row it could not read.
//
// Mutation: drop the check that the value ends the property and `4.5 * 2`
// reads as 4.5.
func TestScalarsReadsOnlyAWholeConstant(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"contract/brand.ts": "export const BRAND_CONTRAST_PAIRS = [\n" +
			"  { ground: \"light\", min: 4.5, refuses: true },\n" +
			"  { \"ground\": 'dark', min: 3, refuses: false },\n" +
			"  { ground: GROUND, min: 4.5 * 2, refuses: !open },\n" +
			"] as const;",
	})
	body, err := clientsource.Literal(root, "BRAND_CONTRAST_PAIRS")
	if err != nil {
		t.Fatalf("Literal: %v", err)
	}
	for key, want := range map[string][]string{
		"ground":  {"light", "dark"},
		"min":     {"4.5", "3"},
		"refuses": {"true", "false"},
	} {
		if got := clientsource.Scalars(body, key); !slices.Equal(got, want) {
			t.Errorf("Scalars(%s) = %q, want %q", key, got, want)
		}
	}
}

// A SPREAD IS REFUSED, because the members it brings are declared somewhere
// the literal does not show. A spread into a CALL inside a member is an
// argument, not a member, and is not.
func TestASpreadIsRefused(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]string{
		"into the list":   `const CATEGORIES = [...BASE, "task"] as const;`,
		"into an element": `const CATEGORIES = [{ ...base, value: "task" }];`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := tree(t, map[string]string{"routes/Activity.tsx": source})
			if _, err := clientsource.Literal(root, "CATEGORIES"); err == nil ||
				!strings.Contains(err.Error(), "spreads") {
				t.Errorf("err = %v, want the spread refused", err)
			}
		})
	}
	root := tree(t, map[string]string{
		"routes/Activity.tsx": `const CATEGORIES = [label("task", ...rest), "system"];`,
	})
	if _, err := clientsource.Literal(root, "CATEGORIES"); err != nil {
		t.Errorf("a spread into a call's arguments was refused: %v", err)
	}
}

// A DECLARATION THE CONTRACT DOES NOT NAME IS REFUSED, and so is one read
// with a reader the contract does not give it.
//
// This is the half of "one registry, both ways" the contract's own test
// cannot walk: a gate holding a declaration nobody registered is a comparison
// no table knows about.
func TestAReaderRefusesWhatTheContractDoesNotName(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"lib/x.ts": "export const UNREGISTERED = [\"a\"];\nexport type CATEGORIES = \"a\";\n",
	})
	if _, err := clientsource.Literal(root, "UNREGISTERED"); err == nil ||
		!strings.Contains(err.Error(), "not in the contract") {
		t.Errorf("err = %v, want an unregistered declaration refused", err)
	}
	if _, err := clientsource.Union(root, "CATEGORIES"); err == nil ||
		!strings.Contains(err.Error(), "reads CATEGORIES as a literal") {
		t.Errorf("err = %v, want a declaration read with the wrong reader refused", err)
	}
}

// A FILE THAT DOES NOT SCAN FAILS THE READ, rather than being skipped: a gate
// that reads fewer files than it thinks reports a pass it did not earn.
//
// AND A BRACKET CLOSING THE WRONG KIND OF BRACKET IS A FILE THAT DOES NOT
// SCAN. It is the one symptom a scanner that lost its place is nearly certain
// to show, so it is checked for every bracket rather than only the braces the
// scanner's modes turn on.
func TestAFileThatDoesNotScanFailsTheRead(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]string{
		"a string":      "const x = \"never closed;\n",
		"a comment":     "/* never closed\n",
		"a regex":       "const r = /never closed\n",
		"a brace":       "function f() {\n",
		"a paren":       "const x = f(1, [2]\n",
		"a tag":         "const e = <div>never closed;\n",
		"the wrong one": "const x = [f(1]);\n",
		"nothing":       "const x = 1);\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := tree(t, map[string]string{
				"routes/Activity.tsx": "const CATEGORIES = [\"task\"] as const;\n",
				"routes/Broken.tsx":   source,
			})
			if _, err := clientsource.Literal(root, "CATEGORIES"); err == nil ||
				!strings.Contains(err.Error(), "Broken.tsx:1") {
				t.Errorf("err = %v, want the broken file named", err)
			}
		})
	}
}

// CALLS SEES A MULTI-LINE FIRST ARGUMENT.
//
// A formatter wraps a call whose arguments do not fit, and `useQuery(\n
// "config_diff",` is the same call as the one that fits on a line; so is a
// method call, one with type arguments, and one inside markup or a template's
// substitution. The files are named relative to the tree, once each however
// many times a file makes the call.
func TestCallsSeesAMultiLineFirstArgument(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"routes/admin/Config.tsx": "const one = useQuery(\n  \"config_diff\",\n  { id },\n" +
			"  { enabled: true },\n);\nconst two = useQuery(\"config_diff\");\n" +
			"const three = useQuery<\"stream\">('stream');\n",
		"routes/Activity.tsx": "const page = await socket.query(\n\t// the log\n\t\"events\", params);\n" +
			"export const A = () => <p>it's {useQuery(\"meets\").data}</p>;\n" +
			"const s = `${query(\"event\")}`;\n",
	})
	got, err := clientsource.Calls(root, "useQuery", "query")
	if err != nil {
		t.Fatalf("Calls: %v", err)
	}
	want := map[string][]string{
		"config_diff": {"routes/admin/Config.tsx"},
		"stream":      {"routes/admin/Config.tsx"},
		"events":      {"routes/Activity.tsx"},
		"meets":       {"routes/Activity.tsx"},
		"event":       {"routes/Activity.tsx"},
	}
	if len(got) != len(want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
	for kind, files := range want {
		if !slices.Equal(got[kind], files) {
			t.Errorf("%s is called from %v, want %v", kind, got[kind], files)
		}
	}
}

// CALLS READS A FILE THAT SPELLS ANY ONE OF ITS CALLEES.
//
// Calls passes over, unlexed, a file whose text spells none of the callees —
// so a file spelling exactly one of them has to be read whichever one it is
// and wherever that one sits in the list. Each screen here spells exactly one
// (`useQuery` holds no lowercase `query`), and the callees are asked for in
// both orders.
func TestCallsReadsAFileSpellingAnyOneCallee(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"routes/Hook.tsx": "const h = useQuery(\"hook_kind\");\n",
		"routes/Bare.tsx": "const r = await query(\"bare_kind\");\n",
	})
	want := map[string][]string{
		"hook_kind": {"routes/Hook.tsx"},
		"bare_kind": {"routes/Bare.tsx"},
	}
	for _, callees := range [][]string{{"useQuery", "query"}, {"query", "useQuery"}} {
		got, err := clientsource.Calls(root, callees...)
		if err != nil {
			t.Fatalf("Calls(%v): %v", callees, err)
		}
		if !maps.EqualFunc(got, want, slices.Equal) {
			t.Errorf("Calls(%v) = %v, want %v", callees, got, want)
		}
	}
}

// CALLS IGNORES A VARIABLE FIRST ARGUMENT.
//
// A hook's own definition, a generic wrapper and a computed name all hand the
// callee something other than a kind this package can read; none of them is
// in the answer, and nor is a name the callee merely resembles.
func TestCallsIgnoresAVariableFirstArgument(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"lib/useQuery.ts": "export function useQuery<K extends QueryName>(what: K, params?: P) {\n" +
			"  return socket.query(what, params);\n}\n" +
			"const a = useQuery(kind);\nconst b = useQuery(\"a\" + suffix);\n" +
			"const c = useQuery(cond ? \"x\" : \"y\");\nconst d = refetchQuery(\"nope\");\n" +
			"const e = useQueryState(\"nope\");\nconst f = query.name(\"nope\");\n" +
			"const g = useQuery(`t_${x}`);\nconst h = query < limit;\n",
	})
	got, err := clientsource.Calls(root, "useQuery", "query")
	if err != nil {
		t.Fatalf("Calls: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("calls = %v, want none", got)
	}
}

// A SCALAR IS ITS ONE LITERAL, WHATEVER THE LAYOUT.
//
// A number is answered as the text it is written in — the gate parses it, so
// a separator or a radix prefix is the value it spells — and a string as its
// value, in either quote or a template.
func TestAScalarIsItsOneLiteral(t *testing.T) {
	t.Parallel()
	for source, want := range map[string]string{
		"export const MAX_EVENTS = 400;":                      "400",
		"const MAX_EVENTS: number = 4_00\nexport const X = 1": "4_00",
		"export const MAX_EVENTS = 400 as const;":             "400",
		"const MAX_EVENTS = -1":                               "-1",
		"const MAX_EVENTS = 0x190 // the feed\n":              "0x190",
		"const MAX_EVENTS = 'feed';":                          "feed",
		"const MAX_EVENTS = `feed`\n\"use strict\";":          "feed",
		"{\n  /** The feed. */\n  const MAX_EVENTS = 400\n}":  "400",
	} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			got, err := clientsource.Scalar(tree(t, map[string]string{"protocol/wire.ts": source}),
				"MAX_EVENTS")
			if err != nil {
				t.Fatalf("Scalar: %v", err)
			}
			if got != want {
				t.Errorf("Scalar = %q, want %q", got, want)
			}
		})
	}
}

// AND AN EXPRESSION IS NOT ONE, however it starts.
//
// `200 * 2` begins with a number, and so does `400\n  * 2` — which is one
// expression across two lines, not a literal followed by a statement. A reader
// that took the first token would hand a gate the part of the arithmetic it
// happens to see, and the gate would compare the engine's value against half
// of the client's.
func TestAScalarThatIsAnExpressionIsRefused(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]string{
		"arithmetic":         "const MAX_EVENTS = 200 * 2;",
		"across a line":      "const MAX_EVENTS = 400\n  * 2;",
		"a call on the next": "const MAX_EVENTS = 400\n(feed)",
		"a name":             "const MAX_EVENTS = LIMIT;",
		"a member":           "const MAX_EVENTS = limits.feed;",
		"a template chunk":   "const MAX_EVENTS = `f${x}`;",
		"a negative string":  "const MAX_EVENTS = -\"1\";",
		"an array":           "const MAX_EVENTS = [400];",
		"no value":           "declare const MAX_EVENTS: number;",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, err := clientsource.Scalar(tree(t, map[string]string{"protocol/wire.ts": source}),
				"MAX_EVENTS"); err == nil {
				t.Errorf("Scalar = %q, want the expression refused", got)
			}
		})
	}
}

// THE EXPORTS WALK SEES EVERY NAME, OR REFUSES.
//
// Every declaration form answers its own name — a `const` whatever its
// annotation's commas, a type, an interface, a function, a class, an enum —
// and `export` as a key or a member is not a statement. What it cannot see
// through is refused rather than skipped: a re-export, a default, a star, and
// a `const` naming two things, because the contract's "every export is a row"
// half would pass a module exporting more than the walk returned.
func TestTheExportsWalkSeesEveryNameOrRefuses(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"contract/a.ts": "import { type B } from \"./b.ts\";\n" +
			"export const A: ReadonlyMap<string, number> = new Map<string, number>([[\"x\", 1]]);\n" +
			"export type U = \"a\" | \"b\";\nexport interface I { export: string }\n" +
			"const local = { export: 1 };\n",
		"contract/b.ts": "/** export const NOT = 1 */\nexport function f() {}\n" +
			"export declare const D: number;\nexport enum E { A }\nexport class C {}\n" +
			"export const S = new Set([\"a\", \"b\"])\nexport interface B {}\n",
	})
	got, err := clientsource.Exports(root)
	if err != nil {
		t.Fatalf("Exports: %v", err)
	}
	want := []string{"A", "B", "C", "D", "E", "I", "S", "U", "f"}
	var names []string
	for name := range got {
		names = append(names, name)
	}
	slices.Sort(names)
	if !slices.Equal(names, want) {
		t.Errorf("exports = %v, want %v", names, want)
	}

	for name, source := range map[string]string{
		"an export list":     "const a = 1;\nexport { a };\n",
		"a re-export":        "export { a } from \"./b.ts\";\n",
		"a star":             "export * from \"./b.ts\";\n",
		"a type re-export":   "export type { A } from \"./b.ts\";\n",
		"a default":          "export default [\"a\"];\n",
		"two names":          "export const a = 1, b = 2;\n",
		"two names, wrapped": "export const a = [\n  1,\n],\n  b = 2;\n",
		"a destructuring":    "export const { a, b } = values;\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, err := clientsource.Exports(tree(t, map[string]string{"contract/x.ts": source})); err == nil {
				t.Errorf("exports = %v, want the module refused", got)
			}
		})
	}
}

// A PROPERTY IS ITS OWN LITERAL, read with every other reader.
//
// A table keyed by name whose rows are lists — `ACTIONS.set_pins.args` — is
// read one row at a time, and each row is a [clientsource.Body] the string
// readers take. What is NOT a literal is refused rather than read as empty,
// because an empty list is exactly what a gate reads as "nothing to check".
func TestAPropertyIsReadAsItsOwnLiteral(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"contract/actions.ts": "export const ACTIONS = {\n" +
			"  set_pins: { args: [\"views\", 'favorites'], domain: \"tracker\" },\n" +
			"  \"update_work_item\": {\n    args: [\"item\",\n \"assignee\"] as const,\n" +
			"    domain: \"tracker\", refreshes: [] },\n" +
			"  named: { args: ELSEWHERE },\n" +
			"  trailing: { args: [\"x\"].concat(y) },\n" +
			"} as const;",
	})
	body, err := clientsource.Literal(root, "ACTIONS")
	if err != nil {
		t.Fatalf("Literal: %v", err)
	}
	row, err := clientsource.Property(body, "update_work_item")
	if err != nil {
		t.Fatalf("Property: %v", err)
	}
	args, err := clientsource.Property(row, "args")
	if err != nil {
		t.Fatalf("Property(args): %v", err)
	}
	if got := clientsource.Strings(args); !slices.Equal(got, []string{"item", "assignee"}) {
		t.Errorf("args = %q, want [item assignee]", got)
	}
	if got := clientsource.Field(row, "domain"); !slices.Equal(got, []string{"tracker"}) {
		t.Errorf("domain = %q, want [tracker]", got)
	}
	empty, err := clientsource.Property(row, "refreshes")
	if err != nil || len(clientsource.Strings(empty)) != 0 {
		t.Errorf("an empty list is a list: %q, %v", clientsource.Strings(empty), err)
	}
	for _, key := range []string{"named", "trailing"} {
		row, err := clientsource.Property(body, key)
		if err != nil {
			t.Fatalf("Property(%s): %v", key, err)
		}
		if _, err := clientsource.Property(row, "args"); err == nil {
			t.Errorf("%s.args is not a literal this reader can see, and was read", key)
		}
	}
	if _, err := clientsource.Property(body, "missing"); err == nil {
		t.Error("a key the literal does not carry was read as empty rather than refused")
	}
	if _, err := clientsource.Property(args, "item"); err == nil {
		t.Error("an array has no properties, and one was read")
	}
}

// THE WIRE'S MODULE IS READ WHOLE: every interface declared under the named
// directories, unregistered, with what it extends from anywhere in the tree,
// and none declared elsewhere. A name declared twice is refused, as one
// declaration read by name is.
func TestInterfacesReadsEveryDeclarationUnderItsDirectories(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"protocol/types.ts": "export interface Row extends Base {\n  open: boolean;\n  key?: string\n}\n" +
			"interface Page<T> { rows: T[]; more?: boolean }\nconst interfaceLike = 1;\n",
		"contract/wire.ts":        "export interface Told { told: number }\n",
		"components/base.ts":      "export interface Base { id: string; open?: boolean }\n",
		"components/Screen.tsx":   "interface Props { shown: boolean }\n",
		"protocol/types.test.ts":  "interface Row { quoted: true }\n",
		"protocol/elsewhere.d.ts": "",
	})
	got, err := clientsource.Interfaces(root, "protocol", "contract")
	if err != nil {
		t.Fatalf("Interfaces: %v", err)
	}
	want := map[string][]clientsource.Member{
		"Row":  {{Name: "id"}, {Name: "open"}, {Name: "key", Optional: true}},
		"Page": {{Name: "rows"}, {Name: "more", Optional: true}},
		"Told": {{Name: "told"}},
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("Interfaces = %v, want %v", got, want)
	}
	twice := tree(t, map[string]string{
		"protocol/a.ts": "export interface Row { a: string }\n",
		"protocol/b.ts": "export interface Row { b: string }\n",
	})
	if _, err := clientsource.Interfaces(twice, "protocol"); err == nil {
		t.Error("two declarations of Row read as one")
	}
}
