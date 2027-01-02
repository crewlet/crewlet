set -u
cd dashboard && npm ci --no-audit --no-fund > /tmp/ci.log 2>&1 || { tail -20 /tmp/ci.log; exit 1; }
export CI=1 DEBUG_PRINT_LIMIT=0; RED=0; date +%T

cd ..; python3 rig/breaks/web.py breaks_jw 2>&1 | cut -c1-500; [ ${PIPESTATUS[0]} = 0 ] || RED=1; date +%T
exit $RED
