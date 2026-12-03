export const API_BASE = "/api/v1";

const AS_OF_PATHS = ["/overview", "/work-items", "/topology", "/posture"];

/** Formats a time exactly as the server's store.FormatTime does (UTC, milliseconds, Z). */
export function serverTime(time: Date): string {
  return time.toISOString();
}

/** Reports whether the endpoint renders a point-in-time view. */
export function honoursAsOf(path: string): boolean {
  const bare = path.split("?")[0] ?? path;
  return AS_OF_PATHS.includes(bare);
}

/**
 * Builds the URL of an API path. It adds `as_of` only for the endpoints that honour it, and
 * never for the detail of one work item.
 */
export function apiUrl(path: string, asOf: Date | null = null): string {
  const url = `${API_BASE}${path}`;
  if (asOf === null || !honoursAsOf(path)) {
    return url;
  }
  const separator = url.includes("?") ? "&" : "?";
  return `${url}${separator}as_of=${encodeURIComponent(serverTime(asOf))}`;
}

/** The path of the live state of the components of one environment. */
export function observationPath(env: string): string {
  return `/observation${query({ env })}`;
}

/** The path of the catalog of application packs for one environment, or for the first. */
export function catalogPath(env: string): string {
  return `/packs${query({ env })}`;
}

/** The path of the installed packs of one environment, or of one of them by name. */
export function environmentPacksPath(env: string, name?: string): string {
  const packs = `/environments/${encodeURIComponent(env)}/packs`;
  return name === undefined ? packs : `${packs}/${encodeURIComponent(name)}`;
}

/** The path that answers the generated inputs of an installed pack with their values. */
export function packCredentialsPath(env: string, name: string): string {
  return `${environmentPacksPath(env, name)}/credentials`;
}

/** The path that saves the inputs of an installed host pack, such as a licence. */
export function packInputsPath(env: string, name: string): string {
  return `${environmentPacksPath(env, name)}/inputs`;
}

/** The path of a runbook of a pack, below which it runs and has its standing approval. */
export function runbookPath(pack: string, name: string): string {
  return `/runbooks/${encodeURIComponent(pack)}/${encodeURIComponent(name)}`;
}

/** Builds a query string from the defined, non-empty parameters. */
export function query(params: Record<string, string | number | undefined>): string {
  const search = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value !== undefined && value !== "") {
      search.set(key, String(value));
    }
  }
  const text = search.toString();
  return text === "" ? "" : `?${text}`;
}
