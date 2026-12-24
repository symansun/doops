export interface PortalPublicConfig {
  showGitHubLinks: boolean
}

export const DEFAULT_PORTAL_PUBLIC_CONFIG: PortalPublicConfig = {
  showGitHubLinks: true,
}

export function parsePortalBooleanFlag(raw: string | undefined, defaultValue: boolean): boolean {
  if (raw == null) return defaultValue
  const normalized = raw.trim().toLowerCase()
  if (!normalized) return defaultValue
  if (
    normalized === "0" ||
    normalized === "false" ||
    normalized === "no" ||
    normalized === "off" ||
    normalized === "disable" ||
    normalized === "disabled"
  ) {
    return false
  }
  if (
    normalized === "1" ||
    normalized === "true" ||
    normalized === "yes" ||
    normalized === "on" ||
    normalized === "enable" ||
    normalized === "enabled"
  ) {
    return true
  }
  return defaultValue
}

/**
 * Reads runtime public portal display flags from server process environment so one
 * immutable Web image can toggle GitHub links per deployment without rebuilding.
 */
export function readPortalPublicConfig(
  env: Record<string, string | undefined> = process.env,
): PortalPublicConfig {
  const rawShowGitHub =
    env.DOOPS_SHOW_GITHUB_LINKS ??
    env.DOOPS_CONSOLE_SHOW_GITHUB_LINKS ??
    env.NEXT_PUBLIC_DOOPS_SHOW_GITHUB_LINKS
  return {
    showGitHubLinks: parsePortalBooleanFlag(rawShowGitHub, DEFAULT_PORTAL_PUBLIC_CONFIG.showGitHubLinks),
  }
}
