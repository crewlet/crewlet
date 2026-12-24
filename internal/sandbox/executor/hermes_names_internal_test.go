package executor

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// hermesNamesProbe parses the two scripts that read Hermes's own code (argv[1]
// the carry script, argv[2] the plugin) and prints a line for each name they
// read that the carry script's lists lack, for each the lists hold that neither
// reads, for each checkout entry whose call neither makes, and for a logger only
// one of them names. A name read is one imported from a
// module outside the standard library, one taken off such a module or off what
// mcp_config answers, a hook the plugin registers, or a call it makes to Hermes's
// gateway. A class's own name (dotted) is held one way: a script reads it off something.
const hermesNamesProbe = `import ast, importlib.util, sys
spec = importlib.util.spec_from_file_location("carry", sys.argv[1])
carry = importlib.util.module_from_spec(spec)
spec.loader.exec_module(carry)
places = lambda module: (module,) if isinstance(module, str) else module
plugin_entries = [e for _loses, entries in carry.PLUGIN_INTERNALS for e in entries]
judged = {(p, n) for m, n in [*carry.CONTRACT_INTERNALS, *plugin_entries] if n for p in places(m)}
members = {(m, n) for m, n in judged if "." in n and not n.startswith("'")}
judged -= members
calls = {(m, n): c for entries in carry.CHECKOUT_INTERNALS.values() for m, n, c in entries}
listed = judged | {(m, n.split(".")[0]) for m, n in calls}
modules = {m for m, _n in listed}
read, attributes, made = set(), set(), set()
for path in sys.argv[1:3]:
    tree = ast.parse(open(path, encoding="utf-8").read())
    held, imported = {}, {}
    for node in ast.walk(tree):
        if isinstance(node, ast.ImportFrom) and node.module.split(".")[0] not in sys.stdlib_module_names:
            for a in node.names:
                whole = node.module + "." + a.name
                if whole in modules:
                    held[a.asname or a.name] = (whole,)
                else:
                    read.add((node.module, a.name))
                    imported[a.asname or a.name] = (node.module, a.name)
        elif isinstance(node, ast.Import):
            for a in node.names:
                if a.name.split(".")[0] not in sys.stdlib_module_names:
                    held[a.asname or a.name] = (a.name,)
        elif isinstance(node, ast.Assign) and ast.unparse(node.value) == "mcp_config()":
            held[node.targets[0].id] = carry.MCP_PLACES
    for node in ast.walk(tree):
        if isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute) and \
                node.func.attr in ("register_hook", "rpc") and isinstance(node.args[0], ast.Constant):
            module = "gateway" if node.func.attr == "rpc" else "hermes_cli.plugins"
            read.add((module, repr(ast.literal_eval(node.args[0]))))
        if isinstance(node, ast.Call):
            of, f = [], node.func
            if isinstance(f, ast.Name) and f.id in imported:
                of = [imported[f.id]]
            elif isinstance(f, ast.Attribute):
                of = [(module, f.attr) for module in held.get(ast.unparse(f.value), ())]
            made |= {(*name, len(node.args), frozenset(k.arg for k in node.keywords if k.arg)) for name in of}
        if isinstance(node, ast.Attribute):
            attributes.add(node.attr)
            of = ast.unparse(node.value)
            for module in carry.MCP_PLACES if of == "mcp_config()" else held.get(of, ()):
                read.add((module, node.attr))
        if isinstance(node, ast.Assign) and ast.unparse(node.targets[0]) == "_LOST_LOGGERS":
            loggers = set(ast.literal_eval(node.value))
for module, name in sorted(read - listed):
    print("read, not listed: %s.%s" % (module, name))
for (module, name), call in sorted(calls.items()):
    if (module, name) not in read:
        print("listed, not read: %s.%s" % (module, name))
    elif call is not None and (module, name, call[0], frozenset(call[1:])) not in made:
        print("listed by a call neither makes: %s.%s" % (module, name))
for module, name in sorted((judged - read) | {(m, n) for m, n in members if n.split(".")[1] not in attributes}):
    print("listed, not read: %s.%s" % (module, name))
for name in sorted(loggers ^ {m for m, n in plugin_entries if n is None}):
    print("a logger one of them lacks: " + name)
print("read %d" % len(read))
`

// EVERY NAME OF HERMES'S THE RUN READS, REGISTERS OR CALLS IS LISTED, so a release bump has one place to
// check against its source, and a launch can say which it lacks: a name read and
// not listed is one a release moves without anybody being told.
//
// Mutation: drop an entry from any of the carry script's three lists, list one that is
// only mirrored or a call neither script makes, read one more name in either script, or
// register one more hook, and this names it.
func TestEveryNameOfHermessTheRunReadsIsListed(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case parses the run's scripts", "install python3")
	out, err := exec.Command(python, "-I", "-B", "-c", hermesNamesProbe, "hermes_carry.py", "hermes_plugin.py").CombinedOutput()
	if err != nil {
		t.Fatalf("the probe: %v: %s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if got := lines[len(lines)-1]; len(lines) != 1 || got == "read 0" {
		t.Errorf("the scripts and their lists of Hermes's names disagree:\n%s", out)
	}
}
