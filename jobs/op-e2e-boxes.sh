set -u
date +%T; export GOTOOLCHAIN=auto GOFLAGS=; git clone -q --filter=blob:none https://github.com/crewlet/crewlet-operator /tmp/op && git -C /tmp/op checkout -q 76e30426f5be4df60b0f540377e547c1f7916058 && git -C /tmp/op log -1 --format='%h %s' || exit 1
mkdir -p /tmp/bin; export PATH=/tmp/bin:$PATH
V=$(curl -fsSL -o /dev/null -w '%{url_effective}' https://github.com/goreleaser/goreleaser/releases/latest | sed 's#.*/tag/##'); echo "goreleaser $V"
curl -fsSL "https://github.com/goreleaser/goreleaser/releases/download/$V/goreleaser_Linux_x86_64.tar.gz" | tar -xz -C /tmp/bin goreleaser || exit 1
make image > /tmp/image.log 2>&1; r=$?; echo "image $r"; [ $r -eq 0 ] || { tail -n 40 /tmp/image.log | cut -c1-400; exit 1; }
docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' crewlet:dev; date +%T
docker run -d --restart=always -p 127.0.0.1:5001:5000 --name kind-registry registry:2 > /dev/null || exit 1
docker tag crewlet:dev localhost:5001/crewlet:dev; docker push -q localhost:5001/crewlet:dev || exit 1
cd /tmp/op && make setup-test-e2e kubectl kustomize > /tmp/setup.log 2>&1 || { tail -n 20 /tmp/setup.log; exit 1; }
docker network connect kind kind-registry
for node in $(bin/kind get nodes --name crewlet-operator-test-e2e); do
  docker exec "$node" mkdir -p /etc/containerd/certs.d/localhost:5001
  printf '[host."http://kind-registry:5000"]\n' | docker exec -i "$node" cp /dev/stdin /etc/containerd/certs.d/localhost:5001/hosts.toml
done
PATH="$PWD/bin:$PATH" KIND="$PWD/bin/kind" KUBECTL="$PWD/bin/kubectl" KUSTOMIZE="$PWD/bin/kustomize" KIND_CLUSTER=crewlet-operator-test-e2e \
  CREWLET_IMG=localhost:5001/crewlet:dev test/e2e/box-pods.sh > /tmp/boxes.log 2>&1; r=$?; echo "boxes $r"; cut -c1-400 /tmp/boxes.log | head -n 400; date +%T; exit $r
