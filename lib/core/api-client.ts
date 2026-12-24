import { consoleFetch, httpGatewayErrorMessage, readJsonObject } from "./network-error.ts"

export class ApiClientError extends Error {
  readonly status: number
  readonly code?: string
  readonly data?: Record<string, unknown>

  constructor(message: string, status: number, code?: string, data?: Record<string, unknown>) {
    super(message)
    this.name = "ApiClientError"
    this.status = status
    this.code = code
    this.data = data
  }
}

export interface ApiRequestOptions {
  method?: "GET" | "POST" | "PUT" | "PATCH" | "DELETE"
  body?: Record<string, unknown>
  headers?: HeadersInit
  signal?: AbortSignal
  fallbackError?: string
}

/**
 * Unified JSON HTTP client for console BFF calls.
 * Always routes through consoleFetch (unified network/offline error handling),
 * parses JSON safely via readJsonObject, and throws ApiClientError on non-2xx.
 */
export async function apiRequest<T>(url: string, opts: ApiRequestOptions = {}): Promise<T> {
  const method = opts.method ?? (opts.body !== undefined ? "POST" : "GET")
  const hasBody = opts.body !== undefined
  const headers: Record<string, string> = {}
  if (opts.headers) {
    new Headers(opts.headers).forEach((value, key) => {
      headers[key] = value
    })
  }
  if (hasBody && !Object.keys(headers).some((k) => k.toLowerCase() === "content-type")) {
    headers["Content-Type"] = "application/json"
  }

  const response = await consoleFetch(url, {
    method,
    headers: Object.keys(headers).length ? headers : undefined,
    body: hasBody ? JSON.stringify(opts.body) : undefined,
    cache: method === "GET" ? "no-store" : undefined,
    signal: opts.signal,
  })

  const data = await readJsonObject(response)
  if (!response.ok) {
    const code = typeof data?.code === "string" ? data.code : undefined
    const message =
      (typeof data?.message === "string" && data.message.trim()) ||
      (typeof data?.error === "string" && data.error.trim()) ||
      httpGatewayErrorMessage(response.status, opts.fallbackError ?? `请求失败（HTTP ${response.status}）`)
    throw new ApiClientError(message, response.status, code, data ?? undefined)
  }
  if (!data) {
    throw new ApiClientError(opts.fallbackError ? `${opts.fallbackError}：返回了无效响应` : "服务返回了无效响应", 502)
  }
  return data as T
}

export function apiGet<T>(url: string, opts: Omit<ApiRequestOptions, "method" | "body"> = {}): Promise<T> {
  return apiRequest<T>(url, { ...opts, method: "GET" })
}

export function apiPost<T>(
  url: string,
  body: Record<string, unknown>,
  opts: Omit<ApiRequestOptions, "method" | "body"> = {},
): Promise<T> {
  return apiRequest<T>(url, { ...opts, method: "POST", body })
}

export function apiPatch<T>(
  url: string,
  body: Record<string, unknown>,
  opts: Omit<ApiRequestOptions, "method" | "body"> = {},
): Promise<T> {
  return apiRequest<T>(url, { ...opts, method: "PATCH", body })
}

export function apiDelete<T>(url: string, opts: Omit<ApiRequestOptions, "method" | "body"> = {}): Promise<T> {
  return apiRequest<T>(url, { ...opts, method: "DELETE" })
}
