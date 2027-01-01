set -u
cat > /tmp/in.sh <<'IN'
set -u
podman --version; podman info --format '{{.Host.Security.Rootless}}'
A=$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p'); [ -n "$A" ] || A=$(sed -n 's/^\([0-9.]*\)\t.*/\1/p' /etc/hosts | grep -v '^127' | head -n 1)
echo "the machine is $A"
I=docker.io/alpine/git:latest; podman pull -q $I > /dev/null 2>&1 || echo "no image"
cat > /tmp/serve.sh <<'S'
while true; do printf "HTTP/1.1 200 OK\r\nContent-Length: 5\r\nConnection: close\r\n\r\nhere\n" | nc -l -p 8000; done
S
podman run -d --name web --network host -v /tmp/serve.sh:/serve.sh:ro,z --entrypoint sh $I /serve.sh > /dev/null
sleep 2
ask() { echo "-- $*"; timeout 60 podman run --rm --entrypoint sh "$@" 2>&1 | sed 's/^/   /' | tail -n 14; echo "   exit ${PIPESTATUS[0]}"; }
TRY='git ls-remote "$1" & try=$!; { sleep "$2"; kill "$try"; } & wait "$try"'
W="wget -T 5 -qO-"
echo "from the machine itself:"; podman run --rm --network host --entrypoint sh $I -c "$W http://$A:8000/"
podman network create boxes > /dev/null 2>&1
for N in pasta boxes; do
echo "== network $N"
ask --network $N $I -c "ip -4 -o addr | cut -c1-80; $W http://$A:8000/"
ask --network $N $I -c "grep containers /etc/hosts; $W http://host.containers.internal:8000/"
ask --network $N --add-host fleet.example:host-gateway $I -c "grep fleet /etc/hosts; $W http://fleet.example:8000/"
echo "the engine's own try, at the machine's address and at one where nobody listens"
ask --network $N -e GIT_TRACE_PACKET=1 -e LC_ALL=C $I -c "$TRY" try "git://$A:8000/x" 10
ask --network $N -e GIT_TRACE_PACKET=1 -e LC_ALL=C $I -c "$TRY" try "git://$A:8001/x" 10
ask --network $N $I -c "$W http://example.com/ | head -n 1 | cut -c1-60"
done
podman rm -f web > /dev/null 2>&1
IN
date +%T; docker pull -q quay.io/podman/stable:latest
docker run --rm --privileged --user podman -v /tmp/in.sh:/in.sh:ro quay.io/podman/stable:latest bash /in.sh 2>&1 | cut -c1-240; date +%T
