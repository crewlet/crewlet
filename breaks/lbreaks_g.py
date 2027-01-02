"""lbreaks_g.py [N]: how many planted layout mistakes there are, or plants the Nth and says its name. Run from dashboard/."""
import sys
T = "src/routes/settings/FleetGrowth.tsx"
ONE = " style={{ whiteSpace: \"nowrap\" }}"
B = [
 ("who has the data, on one line", T, "          <Text as=\"p\" variant=\"body\">\n            {keeper.id} has it alone", "          <Text as=\"p\" variant=\"body\"" + ONE + ">\n            {keeper.id} has it alone"),
 ("how far it is, on one line", T, "          <span>{growthSentence(growth)}</span>", "          <span" + ONE + ">{growthSentence(growth)}</span>"),
 ("who keeps it already, on one line", T, "      <Text as=\"p\" variant=\"body\">\n        They keep", "      <Text as=\"p\" variant=\"body\"" + ONE + ">\n        They keep"),
 ("what is in the way, on one line", T, "      {checking && <Skeleton", "      <p" + ONE + ">{(said?.whys ?? []).join(\" \")}</p>\n      {checking && <Skeleton"),
]
if len(sys.argv) < 2: print(len(B)); sys.exit()
name, file, old, new = B[int(sys.argv[1]) - 1]
t = open(file).read()
if t.count(old) != 1: print(name, t.count(old), "places"); sys.exit(1)
open(file, "w").write(t.replace(old, new)); print(name)
