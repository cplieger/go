import { readFileSync } from "node:fs";
import { mkdir, mkdtemp, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { build } from "esbuild";
import { rolldown } from "rolldown";
import { afterAll, beforeAll, describe, expect, it } from "vitest";

const ROOT = join(import.meta.dirname, "..");
const exported = (file: string): Record<string, string> =>
  (JSON.parse(readFileSync(join(ROOT, file), "utf8")) as { exports: Record<string, string> })
    .exports;

const bundlers: Record<string, (entry: string) => Promise<string>> = {
  async esbuild(entry) {
    const out = await build({
      entryPoints: [entry],
      bundle: true,
      logLevel: "silent",
      write: false,
      format: "esm",
    });
    return out.outputFiles.map((f) => f.text).join("");
  },
  async rolldown(entry) {
    const b = await rolldown({ input: entry, logLevel: "silent" });
    const { output } = await b.generate({ format: "esm" });
    await b.close();
    return output.map((c) => ("code" in c ? c.code : "")).join("");
  },
};

let dir = "";
beforeAll(async () => {
  dir = await mkdtemp(join(tmpdir(), "httpwire-package-"));
  await mkdir(join(dir, "node_modules", "@cplieger"), { recursive: true });
  await symlink(ROOT, join(dir, "node_modules", "@cplieger", "httpwire"), "dir");
});
afterAll(async () => {
  await rm(dir, { recursive: true, force: true });
});

it("npm and JSR have the same entries", () => {
  expect(exported("jsr.json")).toEqual(exported("package.json"));
});

// An app lists the worker script as an entry of its bundle, which holds nothing but its effect.
describe.each(Object.entries(bundlers))("an import for its effect alone, under %s", (_, bundle) => {
  it.each(Object.keys(exported("package.json")))("of %s", async (path) => {
    const entry = join(dir, "entry.js");
    await writeFile(entry, `import "@cplieger/httpwire${path.slice(1)}";\n`);
    const code = (await bundle(entry)).replaceAll(/\/\/.*$/gm, "").trim();
    if (path === "./lists/worker") {
      expect(code).toMatch(/\.onconnect\s*=/);
    } else {
      expect(code).toBe("");
    }
  });
});
