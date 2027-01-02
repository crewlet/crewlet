set -u
date +%T; export GOTOOLCHAIN=auto GOFLAGS=; git clone -q --filter=blob:none https://github.com/crewlet/crewlet-operator /tmp/op && git -C /tmp/op checkout -q 76e30426f5be4df60b0f540377e547c1f7916058 && git -C /tmp/op log -1 --format='%h %s' || exit 1
cd /tmp/op && make lint > /tmp/lint.log 2>&1; r=$?; echo "lint $r"; grep -v '^go: downloading' /tmp/lint.log | tail -n 60 | cut -c1-300
make vet > /tmp/vet.log 2>&1; v=$?; echo "vet $v"; tail -n 20 /tmp/vet.log | cut -c1-300; gofmt -l internal api cmd test; date +%T; [ $r -eq 0 ] && [ $v -eq 0 ]
