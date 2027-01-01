set -u
cat > /tmp/asks.sh <<'IN'
# asks.sh RUNTIME ADDRESS: who is listening at ADDRESS:8000, asked from boxes of RUNTIME.
R=$1 A=$2
ask() { echo "-- $*"; timeout 60 "$R" run --rm "$@" 2>&1 | sed 's/^/   /' | tail -n 12; echo "   exit ${PIPESTATUS[0]}"; }
W="wget -T 5 -qO-"
echo "from the machine itself:"; curl -s -m 5 "http://$A:8000/" || echo "   none"
ask alpine sh -c "$W http://$A:8000/"
ask --add-host fleet.example:host-gateway alpine sh -c "grep fleet /etc/hosts; $W http://fleet.example:8000/"
ask alpine sh -c "cat /etc/hosts; ip -4 -o addr | cut -c1-90; $W http://host.containers.internal:8000/"
"$R" network create boxes > /dev/null 2>&1
ask --network boxes alpine sh -c "ip -4 -o addr | cut -c1-90; $W http://$A:8000/"
ask --network boxes --add-host fleet.example:host-gateway alpine sh -c "grep fleet /etc/hosts; $W http://fleet.example:8000/"
IN
cat > /tmp/in.sh <<'IN'
set -u
podman --version; pasta --version 2>/dev/null | head -n 1
podman info --format '{{.Host.Security.Rootless}} {{.Host.RootlessNetworkCmd}}'; echo "info exit $?"
A=$(hostname -I | cut -d' ' -f1); echo "the machine is $A"
podman pull -q docker.io/library/alpine:latest > /dev/null 2>&1 || podman pull -q quay.io/libpod/alpine:latest
podman tag quay.io/libpod/alpine:latest alpine 2>/dev/null
podman run -d --name web --network host alpine sh -c 'while true; do printf "HTTP/1.1 200 OK\r\nContent-Length: 5\r\nConnection: close\r\n\r\nhere\n" | nc -l -p 8000; done' > /dev/null
sleep 2
bash /asks.sh podman "$A"
podman rm -f web > /dev/null 2>&1
IN
date +%T; docker pull -q quay.io/podman/stable:latest
echo "== Podman's newest, rootless, in a container of its own"
docker run --rm --privileged --user podman -v /tmp/in.sh:/in.sh:ro -v /tmp/asks.sh:/asks.sh:ro quay.io/podman/stable:latest bash /in.sh 2>&1 | cut -c1-240
date +%T; echo "== Podman's newest, as root, likewise"
docker run --rm --privileged -v /tmp/in.sh:/in.sh:ro -v /tmp/asks.sh:/asks.sh:ro quay.io/podman/stable:latest bash /in.sh 2>&1 | cut -c1-240
date +%T; echo "== on the runner itself: its Docker, then its own Podman without root"
A=$(hostname -I | cut -d' ' -f1); echo "the machine is $A"
python3 -c '
import http.server
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self): self.send_response(200); self.send_header("Content-Length", "5"); self.end_headers(); self.wfile.write(b"here\n")
    def log_message(self, *a): pass
http.server.ThreadingHTTPServer(("0.0.0.0", 8000), H).serve_forever()' &
sleep 1; docker pull -q alpine; bash /tmp/asks.sh docker "$A" 2>&1 | cut -c1-240
date +%T; podman --version; podman info --format '{{.Host.Security.Rootless}} {{.Host.RootlessNetworkCmd}}'; echo "info exit $?"
podman pull -q docker.io/library/alpine:latest; bash /tmp/asks.sh podman "$A" 2>&1 | cut -c1-240; date +%T
