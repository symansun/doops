"use client"

import { useState } from "react"
import { KeyRound, LogOut, UserCircle } from "lucide-react"
import { Button, Dialog, DialogBody, DialogContent, DialogFooter, DialogHeader, DialogTitle, DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger, Input, Label } from "@/components/ui"
import type { Session } from "@/lib/core/client"
import { changeAccountPassword, deleteAccount, disableAccount } from "@/lib/console/account"

type AccountMenuProps = {
  session: Session
  onLogout: () => void
  onAccountClosed: () => void
}

export function AccountMenu({ session, onLogout, onAccountClosed }: AccountMenuProps) {
  const [open, setOpen] = useState(false)
  const [currentPassword, setCurrentPassword] = useState("")
  const [newPassword, setNewPassword] = useState("")
  const [confirmPassword, setConfirmPassword] = useState("")
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const [confirmAction, setConfirmAction] = useState<"disable" | "delete" | null>(null)

  function reset() {
    setCurrentPassword("")
    setNewPassword("")
    setConfirmPassword("")
    setError("")
  }

  async function changePassword() {
    if (busy) return
    setBusy(true)
    setError("")
    try {
      await changeAccountPassword(session, currentPassword, newPassword, confirmPassword)
      onAccountClosed()
    } catch (err) {
      setError(err instanceof Error ? err.message : "修改密码失败")
    } finally {
      setBusy(false)
    }
  }

  async function closeAccount(action: "disable" | "delete") {
    if (busy) return
    setBusy(true)
    setError("")
    try {
      if (action === "disable") await disableAccount(session)
      else await deleteAccount(session)
      onAccountClosed()
    } catch (err) {
      setError(err instanceof Error ? err.message : "账号操作失败")
    } finally {
      setBusy(false)
      setConfirmAction(null)
    }
  }

  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="sm" className="max-w-48 gap-1.5" aria-label="打开账号菜单">
            <UserCircle className="size-4" aria-hidden="true" />
            <span className="hidden truncate lg:inline">{session.username || "账号"}</span>
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent>
          <DropdownMenuLabel>{session.username || "当前账号"}</DropdownMenuLabel>
          <DropdownMenuSeparator />
          <DropdownMenuItem onSelect={() => { reset(); setOpen(true) }}>
            <KeyRound className="size-4" aria-hidden="true" />账号设置
          </DropdownMenuItem>
          <DropdownMenuItem onSelect={onLogout}>
            <LogOut className="size-4" aria-hidden="true" />退出登录
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent size="md">
          <DialogHeader>
            <DialogTitle>账号设置</DialogTitle>
          </DialogHeader>
          <DialogBody className="space-y-4">
            <p className="text-sm text-muted-foreground">修改密码至少 12 个字符，并同时包含大小写字母、数字和符号。</p>
            <div className="space-y-2">
              <Label htmlFor="account-current-password">当前密码</Label>
              <Input id="account-current-password" type="password" value={currentPassword} onChange={(event) => setCurrentPassword(event.target.value)} autoComplete="current-password" />
            </div>
            <div className="space-y-2">
              <Label htmlFor="account-new-password">新密码</Label>
              <Input id="account-new-password" type="password" value={newPassword} onChange={(event) => setNewPassword(event.target.value)} autoComplete="new-password" />
            </div>
            <div className="space-y-2">
              <Label htmlFor="account-confirm-password">确认新密码</Label>
              <Input id="account-confirm-password" type="password" value={confirmPassword} onChange={(event) => setConfirmPassword(event.target.value)} autoComplete="new-password" />
            </div>
            {error && <p className="text-sm text-destructive" role="alert">{error}</p>}
          </DialogBody>
          <DialogFooter className="flex-col items-stretch gap-2 sm:flex-row sm:items-center sm:justify-between">
            <div className="flex gap-2">
              <Button variant="outline" onClick={() => setConfirmAction("disable")} disabled={busy}>停用账号</Button>
              <Button variant="danger" onClick={() => setConfirmAction("delete")} disabled={busy}>删除账号</Button>
            </div>
            <Button onClick={() => void changePassword()} disabled={busy || !currentPassword || !newPassword || !confirmPassword}>修改密码</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <Dialog open={confirmAction !== null} onOpenChange={(nextOpen) => { if (!nextOpen) setConfirmAction(null) }}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>{confirmAction === "disable" ? "停用账号" : "删除账号"}</DialogTitle>
          </DialogHeader>
          <DialogBody>
            <p className="text-sm text-muted-foreground">
              {confirmAction === "disable"
                ? "停用后将立即退出，管理员重新启用后才能登录。"
                : "删除后账号及登录凭据将被永久移除，此操作无法撤销。"}
            </p>
            {error && <p className="mt-3 text-sm text-destructive" role="alert">{error}</p>}
          </DialogBody>
          <DialogFooter>
            <Button variant="outline" onClick={() => setConfirmAction(null)} disabled={busy}>取消</Button>
            <Button variant={confirmAction === "delete" ? "danger" : "primary"} onClick={() => confirmAction && void closeAccount(confirmAction)} disabled={busy}>
              {busy ? "处理中..." : "确认"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
