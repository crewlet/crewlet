set -u
date +%T; ONLY='restarts-for-nothing hands-it-over-always' python3 -u rig/breaks/run.py run_p4d 0/1 2>&1 | cut -c1-420; date +%T
