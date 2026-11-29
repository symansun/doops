"use client"

import type { Session } from "./client"
import { consoleFetch, httpGatewayErrorMessage, readJsonObject } from "./network-error"

export interface AccountMutation {
  code?: string
  message?: string
}

function accountHeaders(session: Session): HeadersInit {
  void session
  return { "Content-Type": "application/json" }
}

async function accountRequest(
  session: Session,
  path: string,
  init: RequestInit = {},
  fallback: string,
): Promise<AccountMutation> {
  const res = await consoleFetch(`/api/account/${path}`, {
    ...init,
    headers: { ...accountHeaders(session), ...(init.headers || {}) },
  })
  const data = await readJsonObject(res)
  if (!res.ok) {
    const error = typeof data?.message === "string" ? data.message : typeof data?.error === "string" ? data.error : ""
    throw new Error(error || httpGatewayErrorMessage(res.status, fallback))
  }
  return {
    code: typeof data?.code === "string" ? data.code : undefined,
    message: typeof data?.message === "string" ? data.message : undefined,
  }
}

export function changeAccountPassword(session: Session, currentPassword: string, newPassword: string, confirmPassword?: string): Promise<AccountMutation> {
  return accountRequest(session, "password", {
    method: "POST",
    body: JSON.stringify({ current_password: currentPassword, new_password: newPassword, confirm_password: confirmPassword }),
  }, "修改密码失败")
}

export function disableAccount(session: Session): Promise<AccountMutation> {
  return accountRequest(session, "disable", {
    method: "POST",
    body: JSON.stringify({ disabled: true }),
  }, "停用账号失败")
}

export function deleteAccount(session: Session): Promise<AccountMutation> {
  void session
  return (async () => {
    const res = await consoleFetch("/api/account", { method: "DELETE" })
    const data = await readJsonObject(res)
    if (!res.ok) {
      const error = typeof data?.message === "string" ? data.message : typeof data?.error === "string" ? data.error : ""
      throw new Error(error || httpGatewayErrorMessage(res.status, "删除账号失败"))
    }
    return {
      code: typeof data?.code === "string" ? data.code : undefined,
      message: typeof data?.message === "string" ? data.message : undefined,
    }
  })()
}
