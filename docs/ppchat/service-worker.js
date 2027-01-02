const CACHE_NAME = "ppchat-app-shell-v1";
const APP_SHELL = [
    "./",
    "./index.html",
    "./manifest.webmanifest",
    "./icon-192.png",
    "./icon-512.png",
    "../wasm_exec.js",
    "./main.wasm"
];

self.addEventListener("install", (event) => {
    event.waitUntil(
        caches.open(CACHE_NAME)
            .then((cache) => cache.addAll(APP_SHELL))
            .then(() => self.skipWaiting())
    );
});

self.addEventListener("activate", (event) => {
    event.waitUntil(
        caches.keys()
            .then((names) => Promise.all(
                names.filter((name) => name.startsWith("ppchat-") && name !== CACHE_NAME)
                    .map((name) => caches.delete(name))
            ))
            .then(() => self.clients.claim())
    );
});

self.addEventListener("fetch", (event) => {
    const request = event.request;
    const url = new URL(request.url);
    if (request.method !== "GET" || url.origin !== self.location.origin ||
        !url.pathname.startsWith(new URL(self.registration.scope).pathname)) {
        return;
    }

    event.respondWith(
        fetch(request)
            .then(async (response) => {
                if (response.ok && response.type === "basic") {
                    try {
                        const cache = await caches.open(CACHE_NAME);
                        await cache.put(request, response.clone());
                    } catch (error) {
                        console.error("Failed to cache app response:", error);
                    }
                }
                return response;
            })
            .catch(async () => {
                const cached = await caches.match(request);
                if (cached) return cached;
                if (request.mode === "navigate") {
                    const app = await caches.match("./index.html");
                    if (app) return app;
                }
                return Response.error();
            })
    );
});
