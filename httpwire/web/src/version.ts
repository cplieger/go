/** The version of an API, as `Wire-Version` carries it: `major.minor`. */
export interface ApiVersion {
  /** Grows when a client built for the version before can no longer rely on the API. */
  readonly major: number;
  /** Grows when something is added. */
  readonly minor: number;
}

const VERSION = /^([1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$/;

/** The version `text` spells, as `Wire-Version` and a generated client's `WIRE_VERSION` carry it; undefined for any other text. */
export function parseApiVersion(text: string): ApiVersion | undefined {
  const m = VERSION.exec(text);
  return m === null ? undefined : { major: Number(m[1]), minor: Number(m[2]) };
}

/** Whether an API of version `server` serves a client built for version `built`: the same major, and no lower minor. */
export function apiVersionServes(server: ApiVersion, built: ApiVersion): boolean {
  return server.major === built.major && server.minor >= built.minor;
}
