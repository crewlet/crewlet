set -u
RED=0; date +%T
PKGS="./internal/api/mcpbridge/ ./internal/gitlet/checkrun/ ./internal/sandbox/ ./internal/config/ ./internal/providers/llm/harness/" python3 rig/breaks/one.py breaks_k1 0/1 2>&1 | stdbuf -oL cut -c1-700; [ ${PIPESTATUS[0]} = 0 ] || RED=1; date +%T
exit $RED
