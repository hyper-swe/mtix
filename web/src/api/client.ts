/**
 * REST API client for mtix.
 * All requests include the X-Requested-With: mtix header per security requirements.
 */

const BASE_URL = "/api/v1";

/** Standard request options. */
interface RequestOptions {
  method?: string;
  body?: unknown;
  signal?: AbortSignal;
}

/** API error with status code and message. */
export class ApiError extends Error {
  constructor(
    public readonly status: number,
    message: string,
    public readonly code?: string,
    public readonly redirected = false,
  ) {
    super(message);
    this.name = "ApiError";
  }
}

// Only these server responses establish that the write did not take effect.
const refusals = new Map<number, string[]>([
  [400, ["INVALID_INPUT"]],
  [404, ["NOT_FOUND"]],
  [409, ["CONFLICT", "STALE_EDIT", "INVALID_TRANSITION", "ALREADY_CLAIMED",
    "NODE_BLOCKED", "STILL_DEFERRED", "AGENT_STILL_ACTIVE", "CYCLE_DETECTED"]],
  [413, ["TOO_LARGE"]],
]);

export function isWriteRefusal(error: ApiError): boolean {
  return !error.redirected && refusals.get(error.status)?.includes(error.code ?? "") === true;
}

/**
 * Make an authenticated API request.
 * Includes CSRF header per security requirements.
 */
async function request<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const { method = "GET", body, signal } = options;

  const headers: Record<string, string> = {
    "X-Requested-With": "mtix",
  };

  if (method !== "GET" && method !== "HEAD" && method !== "OPTIONS") {
    headers["X-Agent-ID"] = "web-user";
  }
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
  }

  const response = await fetch(`${BASE_URL}${path}`, {
    method,
    headers,
    body: body !== undefined ? JSON.stringify(body) : undefined,
    signal,
  });

  if (!response.ok) {
    const data = await response.json().catch(() => null);
    const detail = data?.error ?? data;
    const code = typeof detail?.code === "string" && /^[A-Z][A-Z0-9_]*$/.test(detail.code)
      ? detail.code : undefined;
    const message = typeof detail === "string" ? detail : detail?.message;
    throw new ApiError(response.status, typeof message === "string" ? message : `Request failed with status ${response.status}`, code, response.redirected);
  }

  // Handle 204 No Content.
  if (response.status === 204) {
    return undefined as T;
  }

  return response.json() as Promise<T>;
}

/** GET request. */
export function get<T>(path: string, signal?: AbortSignal): Promise<T> {
  return request<T>(path, { signal });
}

/** POST request. */
export function post<T>(
  path: string,
  body?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  return request<T>(path, { method: "POST", body, signal });
}

/** PUT request. */
export function put<T>(
  path: string,
  body?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  return request<T>(path, { method: "PUT", body, signal });
}

/** PATCH request. */
export function patch<T>(
  path: string,
  body?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  return request<T>(path, { method: "PATCH", body, signal });
}

/** DELETE request. */
export function del<T>(path: string, signal?: AbortSignal): Promise<T> {
  return request<T>(path, { method: "DELETE", signal });
}
