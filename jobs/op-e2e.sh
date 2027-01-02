set -u
date +%T; export GOTOOLCHAIN=auto GOFLAGS=; git clone -q --filter=blob:none https://github.com/crewlet/crewlet-operator /tmp/op && git -C /tmp/op checkout -q 76e30426f5be4df60b0f540377e547c1f7916058 && git -C /tmp/op log -1 --format='%h %s' || exit 1
mkdir -p /tmp/bin; export PATH=/tmp/bin:$PATH
V=$(curl -fsSL -o /dev/null -w '%{url_effective}' https://github.com/goreleaser/goreleaser/releases/latest | sed 's#.*/tag/##'); echo "goreleaser $V"
curl -fsSL "https://github.com/goreleaser/goreleaser/releases/download/$V/goreleaser_Linux_x86_64.tar.gz" | tar -xz -C /tmp/bin goreleaser || exit 1
make image > /tmp/image.log 2>&1; r=$?; echo "image $r"; [ $r -eq 0 ] || { tail -n 40 /tmp/image.log | cut -c1-400; exit 1; }
docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' crewlet:dev; date +%T
cd /tmp/op && make test-e2e CREWLET_IMG=crewlet:dev > /tmp/e2e.log 2>&1; r=$?; echo "e2e $r"
grep -E '^ *(---|FAIL|panic|ok|RED)|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:|DATA RACE|\[FAILED\]|\[FAIL\]|Ran [0-9]+ of|^(ok|FAIL)  '  /tmp/e2e.log | cut -c1-900 | head -n 80
grep -c 'PASSED\|• \[' /tmp/e2e.log; tail -n 12 /tmp/e2e.log | cut -c1-300; date +%T; exit $r
