set -u
date +%T; python3 -u rig/breaks/run.py run_p4d 0/5 2>&1 | cut -c1-420; date +%T
