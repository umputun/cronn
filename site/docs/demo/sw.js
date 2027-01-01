// Requests under run/<id>/ go to the page that owns machine <id>; everything else goes to the network.
const demo = new URL(self.registration.scope).pathname;
const root = `${demo}run/`;
const TIMEOUT_MS = 30_000;

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));
self.addEventListener("fetch", (e) => {
  const url = new URL(e.request.url);
  if (url.origin === self.location.origin && url.pathname.startsWith(root)) e.respondWith(relay(e.request, url));
});

async function relay(request, url) {
  const id = url.pathname.slice(root.length).split("/")[0];
  const body = ["GET", "HEAD"].includes(request.method) ? null : await request.arrayBuffer();
  const message = { type: "request", id, method: request.method, path: url.pathname + url.search, headers: [...request.headers], body };
  const pages = (await self.clients.matchAll({ type: "window", includeUncontrolled: true }))
    .filter((c) => [demo, `${demo}index.html`].includes(new URL(c.url).pathname)); // the only page that answers

  const reply = await new Promise((resolve) => {
    const timer = setTimeout(() => resolve(null), pages.length ? TIMEOUT_MS : 0);
    let left = pages.length;
    for (const page of pages) {
      const { port1, port2 } = new MessageChannel();
      port1.onmessage = (e) => {
        if (!e.data && --left) return; // not the owner, and others have not answered yet
        clearTimeout(timer);
        resolve(e.data);
      };
      page.postMessage(message, [port2]);
    }
  });
  if (!reply) return new Response("This cronn is not running any more. Reload the demo page to start it again.", { status: 503 });
  const empty = [204, 205, 304].includes(reply.status);
  return new Response(empty ? null : reply.body, { status: reply.status, headers: reply.headers });
}
