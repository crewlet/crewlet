"""shots2.py FILE MARK…: a trial's own step in a container: FILE takes a picture before each line that has a MARK, beside the test, as shot-<n>-<width>.png."""
import sys
f, marks = sys.argv[1], sys.argv[2:]
out, n = [], 0
for line in open(f).read().split("\n"):
    if any(m in line for m in marks):
        out.append("  await page.screenshot({ path: `./shot-%d-${width}.png` });" % n); n += 1
    out.append(line)
open(f, "w").write("\n".join(out)); print(n, "pictures")
