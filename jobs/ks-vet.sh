set -u
go build ./... > /tmp/b.log 2>&1; echo "build $?"; head -40 /tmp/b.log
go vet ./... > /tmp/v.log 2>&1; V=$?; echo "vet $V $(date +%T)"; grep -v '^#' /tmp/v.log | cut -c1-300 | head -60; [ $V = 0 ] || exit 1
