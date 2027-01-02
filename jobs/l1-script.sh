set -u
sudo apt-get update -q > /dev/null 2>&1; sudo apt-get install -y --no-install-recommends dash busybox mksh > /dev/null 2>&1; export CREWLET_REQUIRE_PREREQUISITES=1

RED=0; date +%T
PKGS="./internal/nodeprogram/" python3 rig/breaks/run.py breaks_l1 0/1 2>&1 | stdbuf -oL cut -c1-700; [ ${PIPESTATUS[0]} = 0 ] || RED=1; date +%T
exit $RED
