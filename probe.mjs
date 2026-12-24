// What a WebSocket that cannot connect says of itself, per Node release.
import net from "node:net"
const closed = await new Promise((resolve) => {
  const s = net.createServer().listen(0, "127.0.0.1", () => { const { port } = s.address(); s.close(() => resolve(port)) })
})
const refusing = net.createServer((c) => c.end("HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n"))
await new Promise((resolve) => refusing.listen(0, "127.0.0.1", resolve))
for (const [name, port] of [["blocked port 1", 1], ["nobody listening", closed], ["answered 503", refusing.address().port]]) {
  const seen = []
  const ws = new WebSocket(`ws://127.0.0.1:${port}/`, { headers: { authorization: "Bearer t" } })
  for (const type of ["open", "error", "close"]) ws.addEventListener(type, () => seen.push(type))
  await new Promise((resolve) => setTimeout(resolve, 3000))
  console.log(`PROBE ${process.version} undici ${process.versions.undici} ${name}: ${seen.join(", ") || "nothing"}; readyState ${ws.readyState}`)
}
process.exit(0)
