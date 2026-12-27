// Run with node --test scripts/web.test.mjs (Node 22+). No network or real service address.
import assert from "node:assert/strict";
import { readFileSync, readdirSync } from "node:fs";
import { test } from "node:test";
import { createHash } from "node:crypto";
import { runInNewContext } from "node:vm";
import { validateOnion } from "../web/onion.js";

const root = new URL("../web/", import.meta.url);
const file = (name) => readFileSync(new URL(name, root));
const manifest = JSON.parse(file("manifest.webmanifest"));

function address(offset) {
  const key = Buffer.from(Array.from({ length: 32 }, (_, i) => (i + offset) & 255));
  const version = Buffer.from([3]);
  const sum = createHash("sha3-256").update(".onion checksum").update(key).update(version).digest();
  const data = Buffer.concat([key, sum.subarray(0, 2), version]);
  const bits = [...data].map((b) => b.toString(2).padStart(8, "0")).join("");
  return (
    bits
      .match(/.{5}/g)
      .map((b) => "abcdefghijklmnopqrstuvwxyz234567"[parseInt(b, 2)])
      .join("") + ".onion"
  );
}

test("browser validator matches reference encodings and rejects mistakes", () => {
  for (let i = 0; i < 24; i++) {
    const a = address(i);
    assert.equal(validateOnion(a.toUpperCase() + ".").valid, true);
    assert.equal(validateOnion(a).valid, true);
    for (const bad of [
      "example.org",
      "host." + a,
      "http://" + a,
      a + "/",
      "0" + a.slice(1),
      a.slice(0, 55) + "a.onion",
    ]) {
      assert.equal(validateOnion(bad).valid, false);
    }
  }
  const a = address(0);
  assert.equal(validateOnion("b" + a.slice(1)).reason, "checksum mismatch");
});

test("stable PWA identity, version and real PNG sizes", () => {
  for (const field of ["id", "start_url", "scope"]) assert.equal(manifest[field], "/");
  assert.equal(manifest.display, "standalone");
  assert.equal(manifest.related_applications[0].url, "/manifest.webmanifest");
  assert.equal(manifest.related_applications[0].platform, "webapp");
  assert.equal(manifest.prefer_related_applications, false);
  const go = file("../main.go")
    .toString()
    .match(/const version = "([^"]+)"/)[1];
  assert.equal(manifest.version, go);
  assert.ok(
    file("client.js")
      .toString()
      .includes('"' + go + '"'),
  );
  const sizes = new Set();
  for (const { src, sizes: dimensions, type, purpose } of manifest.icons) {
    const icon = file(src.slice(1));
    if (type === "image/png") {
      assert.equal(icon.toString("hex", 0, 8), "89504e470d0a1a0a");
      assert.equal(icon.readUInt32BE(16) + "x" + icon.readUInt32BE(20), dimensions);
      sizes.add((purpose || "any") + ":" + dimensions);
    } else {
      assert.equal(type, "image/svg+xml");
      assert.equal(dimensions, "any");
    }
  }
  for (const size of ["any:192x192", "any:512x512", "maskable:512x512"]) assert.ok(sizes.has(size));
  const apple = file("icons/apple-touch-icon.png");
  assert.equal(apple.readUInt32BE(16), 180);
  assert.equal(apple.readUInt32BE(20), 180);
});

test("worker caches just this shell, deletes only its own old cache and skips sensitive requests", async () => {
  const origin = "https://names.example.org";
  const events = {},
    deleted = [];
  let cacheName, paths, pending;
  const self = {
    addEventListener: (name, fn) => {
      events[name] = fn;
    },
    skipWaiting: async () => {},
    clients: { claim: async () => {} },
  };
  const caches = {
    keys: async () => [cacheName, "namemux-shell-old", "other-application"],
    delete: async (name) => deleted.push(name),
    open: async (name) => {
      cacheName = name;
      return {
        addAll: async (files) => {
          paths = files.map((r) => r.path);
        },
      };
    },
  };
  class Request {
    constructor(path) {
      this.path = path;
    }
  }
  runInNewContext(file("sw.js").toString(), { self, caches, Request, URL, location: { origin } });
  const waitUntil = (promise) => {
    pending = promise;
  };
  events.install({ waitUntil });
  await pending;
  assert.ok(cacheName.startsWith("namemux-shell-" + manifest.version + "-"));
  const expected = readdirSync(root, { recursive: true, withFileTypes: true })
    .filter((e) => e.isFile() && e.name !== "sw.js")
    .map((e) =>
      e.name === "index.html" ? "/" : (e.parentPath.endsWith("/icons") ? "/icons/" : "/") + e.name,
    );
  assert.deepEqual([...paths].sort(), expected.sort());
  events.activate({ waitUntil });
  await pending;
  assert.deepEqual(deleted, ["namemux-shell-old"]);
  for (const [method, url, headers] of [
    ["POST", origin + "/mcp"],
    ["GET", origin + "/mcp"],
    ["GET", origin + "/?q=name"],
    ["GET", "https://unrelated.example.org/"],
    ["GET", origin + "/", { Authorization: "example" }],
    ["GET", origin + "/", { Range: "bytes=0-1" }],
    ["POST", origin + "/"],
  ]) {
    events.fetch({
      request: { method, url, headers: new Headers(headers) },
      respondWith: () => assert.fail("should pass through"),
    });
  }
});
