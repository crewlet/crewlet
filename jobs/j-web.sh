set -u
cd dashboard && npm ci --no-audit --no-fund > /tmp/ci.log 2>&1 || { tail -20 /tmp/ci.log; exit 1; }
export CI=1 DEBUG_PRINT_LIMIT=0; RED=0; date +%T

npx --no-install prettier --write src/lib src/routes/settings src/contract src/app/assistant > /tmp/fmt.log 2>&1; echo "FORMAT $?"; echo FORMAT-BEGIN; git diff -- . | gzip -9 | base64 -w 100; echo FORMAT-END
npm run -s typecheck > /tmp/types.log 2>&1; s=$?; echo "types $s"; [ $s = 0 ] || RED=1; head -60 /tmp/types.log | cut -c1-400
npx --no-install vitest run src/routes/settings/ src/lib/ src/styles/ src/app/ src/routes/home/ src/routes/inbox/ > /tmp/unit.log 2>&1; s=$?; echo "unit $s"; [ $s = 0 ] || RED=1
sed 's/\x1b\[[0-9;]*m//g' /tmp/unit.log | grep -E '^ *(FAIL|×|[A-Za-z]*Error:|Tests|Test Files|❯ src)|expected|imeout|^ *[-+] ' | cut -c1-500 | head -120; date +%T
exit $RED
