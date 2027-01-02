set -u
RED=0; date +%T
PKGS="./internal/api/" python3 rig/breaks/one.py breaks_j2 0/1 2>&1 | stdbuf -oL cut -c1-700; [ ${PIPESTATUS[0]} = 0 ] || RED=1; date +%T
exit $RED
