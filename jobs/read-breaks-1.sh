set -u
date +%T; python3 -u rig/breaks/run.py run_p4b 1/6 2>&1 | cut -c1-420; date +%T
