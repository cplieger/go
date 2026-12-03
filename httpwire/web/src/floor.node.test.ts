import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";

const ROOT = join(import.meta.dirname, "..");

const read = (path: string): string => readFileSync(join(ROOT, path), "utf8");

// The sources call ES2024 members (String.prototype.isWellFormed), and a consumer compiles them
// as they ship: `npm run typecheck` compiles src against the declared lib, so a member above it
// fails there before a consumer's build meets TS2550.
describe("the ES2024 floor", () => {
  it("compiles src against ES2024 and nothing newer", () => {
    const { compilerOptions } = JSON.parse(read("tsconfig.json")) as {
      compilerOptions: { target: string; lib: string[] };
    };
    expect(compilerOptions.target).toBe("ES2024");
    expect(compilerOptions.lib).toEqual(["ES2024", "DOM", "DOM.Iterable"]);
  });

  it("is declared in package.json and the README", () => {
    const pkg = JSON.parse(read("package.json")) as { engines?: Record<string, string> };
    expect(pkg.engines).toEqual({ node: ">=22" });
    const readme = read("README.md");
    expect(readme).toContain("`target` and `lib` at ES2024 or later");
    expect(readme).toContain("Node.js 22");
  });
});
