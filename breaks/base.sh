# The same check without the change.
git apply -R ../rig/breaks/change.patch
bash ../rig/breaks/real.sh "$1"
