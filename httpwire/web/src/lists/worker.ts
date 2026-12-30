import { createHost } from "./host.js";

interface SharedScope {
  readonly name: string;
  onconnect: ((ev: MessageEvent) => void) | null;
}

const scope = globalThis as unknown as SharedScope;
const attach = createHost(scope.name);

scope.onconnect = (ev) => {
  const port = ev.ports[0];
  if (port !== undefined) {
    attach(port);
  }
};
