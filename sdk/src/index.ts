/** Offline Procedure input, projected by the runner before execution. Not a live API call. */
export function readProcedureStack(): Readonly<{name:string}> {
  const input=(globalThis as typeof globalThis & {brineProcedureInput?:{version?:unknown;stack?:unknown}}).brineProcedureInput;
  if (input?.version !== 1 || typeof input.stack !== 'string' || !/^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$/.test(input.stack)) throw new Error('Procedure stack input unavailable');
  return Object.freeze({name:input.stack});
}

export interface Stack {
  entrypoint: string;
  name: string;
  [key: string]: unknown;
}

export interface RecipeSummary {
  slug: string;
  name: string;
  category: string;
  description: string;
  created_at: string;
  updated_at: string;
}

export interface BrineClientOptions {
  /** Brine API origin. HTTPS is required except for literal loopback HTTP. */
  origin: string | URL;
  token: string;
}

export class BrineApiError extends Error {
  constructor(message: string, readonly status?: number) {
    super(message);
    this.name = "BrineApiError";
  }
}

export class BrineClient {
  private readonly origin: URL;
  readonly #token: string;

  constructor(options: BrineClientOptions) {
    let origin: URL;
    try {
      origin = new URL(options.origin);
    } catch {
      throw new TypeError("origin must be a valid absolute URL");
    }
    const loopback = origin.hostname === "127.0.0.1" || origin.hostname === "[::1]";
    if (origin.protocol !== "https:" && !(origin.protocol === "http:" && loopback)) {
      throw new TypeError("origin must use HTTPS (HTTP is allowed only for literal loopback)");
    }
    if (origin.username || origin.password || origin.search || origin.hash || origin.pathname !== "/") {
      throw new TypeError("origin must not contain credentials, path, query, or fragment");
    }
    if (!options.token || /[\r\n]/.test(options.token)) {
      throw new TypeError("token must be non-empty and contain no line breaks");
    }
    this.origin = origin;
    this.#token = options.token;
  }

  async listStacks(options: { signal?: AbortSignal } = {}): Promise<Stack[]> {
    return this.#list("stacks", ["entrypoint", "name"], options.signal) as Promise<Stack[]>;
  }

  async listRecipes(options: { signal?: AbortSignal } = {}): Promise<RecipeSummary[]> {
    return this.#list("recipes", ["slug", "name", "category", "description", "created_at", "updated_at"], options.signal) as Promise<RecipeSummary[]>;
  }

  async #list(resource: "stacks" | "recipes", fields: readonly string[], signal?: AbortSignal): Promise<unknown[]> {
    let response: Response;
    try {
      response = await fetch(new URL(`/api/${resource}`, this.origin), {
        method: "GET",
        headers: { Authorization: `Bearer ${this.#token}`, Accept: "application/json" },
        redirect: "error",
        signal,
      });
    } catch (error) {
      if (signal?.aborted) throw error;
      throw new BrineApiError("Brine request failed");
    }
    if (!response.ok) {
      await response.body?.cancel().catch(() => {});
      throw new BrineApiError(`Brine returned HTTP ${response.status}`, response.status);
    }
    let payload: unknown;
    try {
      payload = await response.json();
    } catch (error) {
      if (signal?.aborted) throw error;
      throw new BrineApiError("Brine returned invalid JSON", response.status);
    }
    if (payload === null) return [];
    if (!Array.isArray(payload)) throw new BrineApiError(`Brine returned an invalid ${resource} inventory`, response.status);
    for (const item of payload) {
      if (typeof item !== "object" || item === null || Array.isArray(item) ||
          !fields.every(field => typeof item[field] === "string")) {
        throw new BrineApiError(`Brine returned an invalid ${resource} entry`, response.status);
      }
    }
    return payload;
  }
}
