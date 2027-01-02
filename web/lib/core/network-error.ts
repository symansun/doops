// A browser fetch that gets no HTTP response (offline, DNS, connection reset)
// rejects with a TypeError such as "Failed to fetch". Every console request
// goes through consoleFetch so that case reads the same everywhere; a response
// with an HTTP status, even an error status, is returned unchanged.

export const NETWORK_FAILURE_MESSAGE = "网络连接中断，无法连接控制台服务，请检查网络后重试"

export function httpGatewayErrorMessage(status: number, fallback: string): string {
  if (status === 502 || status === 503 || status === 504) {
    return `控制台或网关服务正在重启或暂时不可用（HTTP ${status}），请稍后重试`
  }
  if (fallback.includes(String(status))) return fallback
  return `${fallback}（HTTP ${status}）`
}

export async function readJsonObject(response: Response): Promise<Record<string, unknown> | null> {
  try {
    const value: unknown = await response.json()
    if (!value || typeof value !== "object" || Array.isArray(value)) return null
    return value as Record<string, unknown>
  } catch {
    return null
  }
}

// Extends TypeError so callers that already treat a fetch TypeError as "the
// request may or may not have arrived" keep doing so.
export class NetworkError extends TypeError {
  constructor() {
    super(NETWORK_FAILURE_MESSAGE)
    this.name = "NetworkError"
  }
}

export function isNetworkError(err: unknown): err is NetworkError {
  return err instanceof NetworkError
}

export function isNetworkFailureMessage(message?: string | null): boolean {
  return Boolean(message && message.includes(NETWORK_FAILURE_MESSAGE))
}

export interface ConsoleErrorBannerInput {
  offline: boolean
  error?: string
  targetsError?: string
  pluginError?: string
  targetsNetworkError?: boolean
  pluginNetworkError?: boolean
}

export interface ConsoleErrorBannerState {
  networkBanner: string | null
  generalError: string | null
  pluginError: string | null
}

/**
 * Normalizes top-level console error banners so offline / unreachable service
 * collapses into a single unified connection-interrupted banner with one retry
 * action, while non-network 4xx/5xx business errors remain explicitly visible.
 */
export function resolveConsoleErrorBanners(input: ConsoleErrorBannerInput): ConsoleErrorBannerState {
  const errorText = (input.error ?? "").trim()
  const targetsText = (input.targetsError ?? "").trim()
  const pluginText = (input.pluginError ?? "").trim()

  const hasNetworkFailure =
    input.offline ||
    Boolean(input.targetsNetworkError) ||
    Boolean(input.pluginNetworkError) ||
    isNetworkFailureMessage(targetsText) ||
    isNetworkFailureMessage(pluginText) ||
    isNetworkFailureMessage(errorText)

  if (hasNetworkFailure) {
    return {
      networkBanner: input.offline
        ? `${NETWORK_FAILURE_MESSAGE}。网络恢复后此提示会自动消失，也可点击重试连接。`
        : NETWORK_FAILURE_MESSAGE,
      generalError: null,
      pluginError: null,
    }
  }

  return {
    networkBanner: null,
    generalError: [errorText, targetsText].filter(Boolean).join("；") || null,
    pluginError: pluginText || null,
  }
}

function aborted(err: unknown, init?: RequestInit): boolean {
  return Boolean(init?.signal?.aborted) || (err instanceof Error && err.name === "AbortError")
}

// subscribeNetworkStatus reports the browser's offline/online events, so the
// console can show a banner while offline. It never retries anything.
export function subscribeNetworkStatus(
  events: Pick<EventTarget, "addEventListener" | "removeEventListener">,
  onChange: (online: boolean) => void,
): () => void {
  const offline = () => onChange(false)
  const online = () => onChange(true)
  events.addEventListener("offline", offline)
  events.addEventListener("online", online)
  return () => {
    events.removeEventListener("offline", offline)
    events.removeEventListener("online", online)
  }
}

export async function consoleFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  try {
    return await globalThis.fetch(input, init)
  } catch (err) {
    // A cancelled request is the caller's own choice, not a network failure.
    if (aborted(err, init)) throw err
    if (err instanceof TypeError) throw new NetworkError()
    throw err
  }
}
