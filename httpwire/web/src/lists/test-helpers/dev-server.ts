import type { IncomingMessage, ServerResponse } from "node:http";
import type { Plugin } from "vite";

interface Space {
  readonly versions: Map<string, number>;
  readonly lines: Set<{ readonly kinds: readonly string[]; readonly res: ServerResponse }>;
  opened: number;
  asked: number;
}

const PREFIX = "/__lists/";

/**
 * The two rows, a read and three calls of the test's own, for a shared worker, whose `fetch` no test
 * can replace. Each `/__lists/<name>/` is a server by itself.
 */
export function listsDevServer(): Plugin {
  const spaces = new Map<string, Space>();
  const answer = (req: IncomingMessage, res: ServerResponse): boolean => {
    const url = new URL(req.url ?? "", "http://localhost");
    if (!url.pathname.startsWith(PREFIX)) {
      return false;
    }
    const [name = "", what = "", kind = ""] = url.pathname.slice(PREFIX.length).split("/");
    const s: Space = spaces.get(name) ?? {
      versions: new Map(),
      lines: new Set(),
      opened: 0,
      asked: 0,
    };
    spaces.set(name, s);
    const version = (k: string): string => `a.${s.versions.get(k) ?? 1}`;
    const word = (kinds: readonly string[]): string =>
      JSON.stringify({ at: Object.fromEntries(kinds.map((k) => [k, version(k)])) });
    const kinds = url.searchParams.getAll("kind");
    res.setHeader("Cache-Control", "no-store");
    switch (what) {
      case "live": {
        s.opened++;
        res.setHeader("Content-Type", "text/event-stream");
        res.write(`event: lists\ndata: ${word(kinds)}\n\n`);
        const line = { kinds, res };
        s.lines.add(line);
        res.on("close", () => s.lines.delete(line));
        return true;
      }
      case "now":
        s.asked++;
        res.end(word(kinds));
        return true;
      case "read":
        res.setHeader("List-Version", `${kind}="${version(kind)}"`);
        res.end(version(kind));
        return true;
      case "change":
        s.versions.set(kind, (s.versions.get(kind) ?? 1) + 1);
        for (const l of s.lines) {
          l.res.write(`event: lists\ndata: ${word(l.kinds)}\n\n`);
        }
        break;
      case "cut":
        for (const l of s.lines) {
          l.res.destroy();
        }
        break;
    }
    res.end(
      JSON.stringify({ opened: s.opened, asked: s.asked, open: [...s.lines].map((l) => l.kinds) }),
    );
    return true;
  };
  return {
    name: "lists-dev-server",
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        if (!answer(req, res)) {
          next();
        }
      });
    },
  };
}
