set -u
cd dashboard && npm ci --no-audit --no-fund > /tmp/ci.log 2>&1 || { tail -20 /tmp/ci.log; exit 1; }
export CI=1 DEBUG_PRINT_LIMIT=0; RED=0; date +%T

sudo apt-get update > /dev/null 2>&1
missing=$(npx --no playwright install-deps --dry-run chromium | sed -n '/^Missing system dependencies/,$s/^  //p'); [ -z "$missing" ] || sudo apt-get install -y --no-install-recommends $missing > /dev/null 2>&1
npx --no playwright install --only-shell chromium 2>&1 | tail -1
npm run test:layout -- src/routes/settings/FleetGrowth.layout.test.tsx > /tmp/layout.log 2>&1; s=$?; echo "layout $s"; [ $s = 0 ] || RED=1
sed 's/\x1b\[[0-9;]*m//g' /tmp/layout.log | grep -E '^ *(FAIL|✓|×|[A-Za-z]*Error:|Caused|Tests|Test Files|❯ src)|expected|imeout|^ *[-+] ' | cut -c1-500 | head -90; date +%T
python3 ../rig/breaks/shots2.py src/routes/settings/FleetGrowth.layout.test.tsx "expect(overflowing(card))" "expect(overflowing(said))" "expect(overflowing(within(which)))" "expect(overflowing(within(asks)))"
npm run test:layout -- src/routes/settings/FleetGrowth.layout.test.tsx > /tmp/shots.log 2>&1; echo "pictures $?"
for f in src/routes/settings/shot-*.png; do [ -e "$f" ] && { echo "SHOT $(basename "$f")"; base64 -w 120 "$f"; echo SHOT-END; }; done; date +%T
exit $RED
