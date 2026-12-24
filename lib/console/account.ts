"use client"

import type { Session } from "../core/client.ts"
import { consoleFetch, httpGatewayErrorMessage, readJsonObject } from "../core/network-error.ts"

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

export async function changeAccountPassword(
  session: Session,
  currentPassword: string,
  newPassword: string,
  confirmPassword?: string,
): Promise<AccountMutation> {
  if (session.demo) {
    if (!currentPassword.trim() || newPassword.length < 8) {
      throw new Error("新密码长度至少为 8 位，且需填写当前密码")
    }
    if (confirmPassword !== undefined && confirmPassword !== newPassword) {
      throw new Error("两次输入的新密码不一致")
    }
    return {
      code: "password_updated",
      message: "演示模式：密码复杂度校验通过（内存沙箱演练，未修改真实凭据）",
    }
  }
  return accountRequest(session, "password", {
    method: "POST",
    body: JSON.stringify({ current_password: currentPassword, new_password: newPassword, confirm_password: confirmPassword }),
  }, "修改密码失败")
}

export async function disableAccount(session: Session): Promise<AccountMutation> {
  if (session.demo) {
    return {
      code: "account_disabled_demo",
      message: "演示模式：账号停用流程演练完成（未修改真实会话）",
    }
  }
  return accountRequest(session, "disable", {
    method: "POST",
    body: JSON.stringify({ disabled: true }),
  }, "停用账号失败")
}

export async function deleteAccount(session: Session): Promise<AccountMutation> {
  if (session.demo) {
    return {
      code: "account_deleted_demo",
      message: "演示模式：账号注销与关联令牌吊销演练完成",
    }
  }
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
}
