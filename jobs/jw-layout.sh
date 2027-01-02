set -u
cd dashboard && npm ci --no-audit --no-fund > /tmp/ci.log 2>&1 || { tail -20 /tmp/ci.log; exit 1; }
export CI=1 DEBUG_PRINT_LIMIT=0; RED=0; date +%T

sudo apt-get update > /dev/null 2>&1
missing=$(npx --no playwright install-deps --dry-run chromium | sed -n '/^Missing system dependencies/,$s/^  //p'); [ -z "$missing" ] || sudo apt-get install -y --no-install-recommends $missing > /dev/null 2>&1
npx --no playwright install --only-shell chromium 2>&1 | tail -1

one() { npm run test:layout -- src/routes/settings/NodeJoins.layout.test.tsx > /tmp/layout.log 2>&1; }
one; s=$?; echo "unbroken $s $(sed 's/\x1b\[[0-9;]*m//g' /tmp/layout.log | grep -E '^ *Tests' | tr -s ' ')"; [ $s = 0 ] || RED=1
for m in $(seq 1 $(python3 ../rig/breaks/lbreaks_j.py)); do n=$(python3 ../rig/breaks/lbreaks_j.py $m) || { echo "NOT PLANTED $m $n"; RED=1; continue; }
  one; b=$?; git checkout -q -- src
  if [ $b = 0 ]; then echo "GREEN (weak) $n"; RED=1; else echo "red $n: $(sed 's/\x1b\[[0-9;]*m//g' /tmp/layout.log | grep -E '^ *(FAIL|×|[A-Za-z]*Error:|Tests)' | head -5 | tr '\n' ' ' | cut -c1-600)"; fi; done; date +%T
exit $RED
