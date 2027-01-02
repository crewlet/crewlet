"""lbreaks_j.py [N]: how many planted layout mistakes there are, or plants the Nth and says its name. Run from dashboard/."""
import sys
CSS, TSX = "src/styles/screens.css", "src/routes/settings/NodeJoins.tsx"
B = [
 ("a name on one line", CSS, ".node-join-line > :first-child {\n  flex: 1 1 auto;\n}", ".node-join-line > :first-child {\n  flex: 1 1 auto;\n  white-space: nowrap;\n}"),
 ("the words take no more room than they need", CSS, ".node-join .crewlet-list__content {\n  flex: 1 1 auto;\n}\n", ""),
 ("a row wraps where its own words don't fit", CSS, "@container page (width < 640px) {\n  .node-join-line {\n    flex-direction: column;\n    align-items: stretch;\n  }\n}", ".node-join-line {\n  flex-wrap: wrap;\n}\n.node-join-line > :first-child {\n  flex-basis: 280px;\n}"),
 ("beside the words on a phone too", CSS, "@container page (width < 640px) {\n  .node-join-line {", "@container page (width < 64px) {\n  .node-join-line {"),
 ("a long name squeezes the buttons", CSS, ".node-join-line > :last-child {\n  flex: none;\n}\n", ""),
 ("the characters break over two lines", TSX, "<span className=\"nowrap\">{join.characters}</span>", "<span>{join.characters}</span>"),
 ("the line runs out of its dialog", TSX, "          <ShownOnce label=\"Line\" value={made.command}>\n", "          <pre style={{ whiteSpace: \"pre\" }}>{made.command}</pre>\n          <ShownOnce label=\"Line\" value={made.command}>\n"),
]
if len(sys.argv) < 2: print(len(B)); sys.exit()
name, file, old, new = B[int(sys.argv[1]) - 1]
t = open(file).read()
if t.count(old) != 1: print(name, t.count(old), "places"); sys.exit(1)
open(file, "w").write(t.replace(old, new)); print(name)
