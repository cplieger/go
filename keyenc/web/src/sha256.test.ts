import { describe, expect, it } from "vitest";
import { Sha256, sha256Hex } from "./sha256.js";

// Uint8Array<ArrayBuffer> rather than a bare Uint8Array: crypto.subtle.digest
// takes BufferSource, which excludes a SharedArrayBuffer-backed view.
const hex = (bytes: Uint8Array<ArrayBuffer>): Promise<string> =>
  crypto.subtle
    .digest("SHA-256", bytes)
    .then((d) => [...new Uint8Array(d)].map((b) => b.toString(16).padStart(2, "0")).join(""));

const enc = new TextEncoder();

describe("sha256Hex", () => {
  it("gives the digest of NIST's examples", () => {
    expect(sha256Hex(enc.encode(""))).toBe(
      "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    );
    expect(sha256Hex(enc.encode("abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq"))).toBe(
      "248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1",
    );
  });

  it("agrees with crypto.subtle at every length around a block", async () => {
    for (let n = 0; n <= 130; n++) {
      const bytes = new Uint8Array(n).map((_, i) => (i * 7 + n) % 256);
      expect(sha256Hex(bytes)).toBe(await hex(bytes));
    }
  });
});

describe("Sha256", () => {
  // From 512 MiB on, the length in bits needs more than 32 bits. The value is sha256sum's.
  it("counts past 512 MiB", { timeout: 120_000 }, () => {
    const h = new Sha256();
    const piece = new Uint8Array(16 * 1024 * 1024);
    for (let i = 0; i < 33; i++) {
      h.update(piece);
    }
    expect(h.hex()).toBe("34ee7fdbf2981413ea9fecf95748b077b97d154d100df6b88cd05433ce086f2e");
  });
});

describe("Sha256.hex is non-consuming", () => {
  // Go's hash.Hash.Sum contract: "it does not change the underlying state".
  // This class exists to mirror Go's digest byte-for-byte, so a divergence in
  // reuse semantics would be a second, quieter way for the two implementations
  // to disagree. Before this was fixed, a second hex() folded a second padding
  // block into the already-finalized state and returned garbage.
  it("returns the same digest when called repeatedly", () => {
    const h = new Sha256().update(enc.encode("abc"));
    const first = h.hex();
    expect(h.hex()).toBe(first);
    expect(h.hex()).toBe(first);
    expect(first).toBe("ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad");
  });

  it("leaves the stream usable, so an interim digest is still correct", async () => {
    const h = new Sha256().update(enc.encode("abc"));
    const interim = h.hex();
    expect(interim).toBe(await hex(enc.encode("abc")));

    h.update(enc.encode("def"));
    expect(h.hex()).toBe(await hex(enc.encode("abcdef")));

    // And the interim digest was not retroactively invalidated.
    expect(interim).toBe(await hex(enc.encode("abc")));
  });

  it("is non-consuming across every padding branch", async () => {
    // The padding branch turns at 55/56 and again at 119/120 bytes, and a
    // reuse bug can hide in whichever branch the fixtures happen to miss.
    for (const n of [0, 1, 55, 56, 57, 63, 64, 65, 119, 120, 121, 200]) {
      const bytes = new Uint8Array(n).map((_, i) => (i * 31 + 7) & 0xff);
      const want = await hex(bytes);
      const h = new Sha256().update(bytes);
      expect(h.hex(), `length ${n}, first call`).toBe(want);
      expect(h.hex(), `length ${n}, second call`).toBe(want);
      // Continuing the stream after a digest still tracks the full input.
      h.update(enc.encode("x"));
      expect(h.hex(), `length ${n}, after continuing`).toBe(
        await hex(new Uint8Array([...bytes, ...enc.encode("x")])),
      );
    }
  });

  it("digests an empty stream without consuming it", async () => {
    const h = new Sha256();
    const empty = await hex(new Uint8Array(0));
    expect(h.hex()).toBe(empty);
    expect(h.hex()).toBe(empty);
    h.update(enc.encode("abc"));
    expect(h.hex()).toBe(await hex(enc.encode("abc")));
  });
});
