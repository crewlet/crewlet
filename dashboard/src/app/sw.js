// The dashboard's service worker: it shows what the engine sends a person while
// they use no dashboard, and opens what a notification is about. It holds no
// copy of the dashboard and answers none of its requests. A classic script of
// its own at one address, because a browser knows a worker by its address and
// takes a changed one there (`contract/push.ts`, `lib/pushDevice.ts`).
//
// A message is the browsers' own declarative one (`internal/webpush`), which
// Safari and Firefox show and open themselves; only a browser without that
// hands it here.
const PICTURE = "/static/dashboard/icons/app-192.png";
const BADGE = "/static/dashboard/icons/badge-96.png";

// THE NEWEST WORKER AT ONCE: it holds nothing an open page depends on.
self.addEventListener("install", () => self.skipWaiting());

self.addEventListener("push", (event) => {
  const { title, body, tag, renotify, timestamp, navigate } = read(event.data);
  event.waitUntil(
    self.registration.showNotification(title, {
      body,
      tag,
      // A browser refuses to ring again for one that takes nobody's place.
      renotify: Boolean(tag && renotify),
      timestamp,
      icon: PICTURE,
      badge: BADGE,
      data: { open: navigate },
    }),
  );
});

// SOMETHING IS SHOWN WHATEVER ARRIVED: a browser that shows nothing for a
// message says so itself, and then stops delivering them.
function read(data) {
  try {
    const { notification } = data.json();
    if (notification.title) return notification;
  } catch {
    // Not a message this worker can read.
  }
  return { title: "Something new in Crewlet", body: "Open Crewlet to see what." };
}

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  event.waitUntil(open(event.notification.data?.open));
});

// IN A TAB THAT HOLDS THE DASHBOARD where there is one, the last used first:
// it goes there itself, which asks about unsaved work before it leaves
// (`app/pressed.ts`).
async function open(address) {
  const at = String(address ?? "").indexOf("#/");
  const hash = at < 0 ? "#/inbox" : address.slice(at);
  const { scope } = self.registration;
  const pages = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
  const page = pages.find(({ url }) => new URL(url).pathname === new URL(scope).pathname);
  if (!page) return self.clients.openWindow(scope + hash);
  page.postMessage({ open: hash });
  return page.focus();
}
