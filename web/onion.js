import { sha3_256 } from "./sha3.js";

// Exactly the same bare v3 check as the server. No host lookup or data persistence.
export function validateOnion(address) {
  const fail = (reason) => ({ valid: false, reason });
  const name = address.replace(/\.$/, "");
  if (name.length !== 62 || !/\.onion$/i.test(name)) {
    return fail("expected a 56-character service label followed by .onion");
  }
  const label = name.slice(0, 56);
  if (/[^\x00-\x7f]/.test(label)) return fail("non-ASCII service label");
  const digits = "abcdefghijklmnopqrstuvwxyz234567";
  const bytes = new Uint8Array(35);
  let bits = 0,
    word = 0,
    i = 0;
  for (const symbol of label.toLowerCase()) {
    const x = digits.indexOf(symbol);
    if (x < 0) return fail("invalid base32 service label");
    word = (word << 5) | x;
    bits += 5;
    if (bits >= 8) {
      bits -= 8;
      bytes[i++] = (word >>> bits) & 255;
    }
  }
  if (bytes[34] !== 3) return fail("unsupported address version");
  const prefix = new TextEncoder().encode(".onion checksum");
  const sum = sha3_256(new Uint8Array([...prefix, ...bytes.subarray(0, 32), 3]));
  if (sum[0] !== bytes[32] || sum[1] !== bytes[33]) return fail("checksum mismatch");
  return { valid: true, reason: "valid v3 format, version and checksum" };
}
