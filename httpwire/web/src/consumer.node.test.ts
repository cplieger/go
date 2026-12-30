import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import * as main from "./index.js";
import * as lists from "./lists/index.js";
import * as testing from "./testing/index.js";

const ROOT = join(import.meta.dirname, "..");

// Node's type stripping loads a `.ts` file but keeps each `./x.js` specifier as written, so this
// hook resolves a missing relative `.js` to its `.ts` source, as a TypeScript-aware loader does.
const HOOK = `import { registerHooks } from "node:module";
registerHooks({
  resolve(specifier, context, next) {
    try {
      return next(specifier, context);
    } catch (e) {
      if (e?.code !== "ERR_MODULE_NOT_FOUND" || !/^\\.\\.?\\/.*\\.js$/.test(specifier)) throw e;
      return next(specifier.slice(0, -3) + ".ts", context);
    }
  },
});`;

const stripped = (entry: string): string[] => {
  const out = execFileSync(
    process.execPath,
    [
      "--experimental-strip-types",
      "--no-warnings",
      "--import",
      `data:text/javascript,${encodeURIComponent(HOOK)}`,
      "--input-type=module",
      "-e",
      `const m = await import(${JSON.stringify(`./${entry}`)});
       const bad = Object.keys(m).filter((k) => m[k] === undefined);
       if (bad.length > 0) throw new Error("undefined exports: " + bad.join(", "));
       process.stdout.write(JSON.stringify(Object.keys(m).sort()));`,
    ],
    { cwd: ROOT, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] },
  );
  return JSON.parse(out) as string[];
};

// Node.js strips types only from erasable syntax (ERR_UNSUPPORTED_TYPESCRIPT_SYNTAX otherwise):
// https://nodejs.org/api/typescript.html#type-stripping
describe("the entries under Node's type stripping", () => {
  it.each([
    ["src/index.ts", main],
    ["src/lists/index.ts", lists],
    ["src/testing/index.ts", testing],
  ])("%s loads with every export the bundled build has", (entry, bundled) => {
    expect(stripped(entry)).toEqual(Object.keys(bundled).sort());
  });
});

// A consumer compiles src with its own tsconfig, and these two flags change what type-checks.
describe("the package's typecheck", () => {
  const read = (path: string): string => readFileSync(join(ROOT, path), "utf8");
  const off = (file: string): Record<string, unknown> =>
    (JSON.parse(read(file)) as { compilerOptions: Record<string, unknown> }).compilerOptions;

  it.each([
    ["tsconfig.loose-optional.json", "exactOptionalPropertyTypes"],
    ["tsconfig.loose-index.json", "noUncheckedIndexedAccess"],
  ])("runs %s, which turns %s off", (file, flag) => {
    const pkg = JSON.parse(read("package.json")) as { scripts: Record<string, string> };
    expect(pkg.scripts["typecheck"]).toContain(`tsc -p ${file}`);
    expect(off(file)[flag]).toBe(false);
  });

  it("refuses syntax type stripping cannot erase", () => {
    expect(off("tsconfig.json")["erasableSyntaxOnly"]).toBe(true);
  });
});
