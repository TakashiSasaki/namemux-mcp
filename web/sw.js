"use strict";
const prefix = "namemux-shell-";
const version = prefix + "0.3.0-1";
const shell = [
  "/",
  "/style.css",
  "/app.js",
  "/client.js",
  "/results.js",
  "/onion.js",
  "/preview.js",
  "/sha3.js",
  "/globe.svg",
  "/favicon.svg",
  "/manifest.webmanifest",
  "/icons/apple-touch-icon.png",
  "/icons/icon-192.png",
  "/icons/icon-512.png",
  "/icons/maskable-512.png",
];
self.addEventListener("install", (event) =>
  event.waitUntil(
    (async () => {
      const cache = await caches.open(version);
      await cache.addAll(
        shell.map((path) => new Request(path, { cache: "reload", credentials: "omit" })),
      );
      await self.skipWaiting();
    })(),
  ),
);
self.addEventListener("activate", (event) =>
  event.waitUntil(
    (async () => {
      const keys = await caches.keys();
      await Promise.all(
        keys.filter((k) => k.startsWith(prefix) && k !== version).map((k) => caches.delete(k)),
      );
      await self.clients.claim();
    })(),
  ),
);
self.addEventListener("fetch", (event) => {
  const req = event.request;
  if (req.method !== "GET" || req.headers.has("Range") || req.headers.has("Authorization")) return;
  const url = new URL(req.url);
  if (url.origin !== location.origin || url.search || !shell.includes(url.pathname)) return;
  event.respondWith(
    (async () => {
      try {
        const reply = await fetch(req);
        if (reply.status < 500) return reply;
        return (await (await caches.open(version)).match(url.pathname)) || reply;
      } catch {
        return (await (await caches.open(version)).match(url.pathname)) || Response.error();
      }
    })(),
  );
});
