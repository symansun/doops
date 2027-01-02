import Link from "next/link"
import { Card } from "@/components/ui"

export default function NoPermissionPage() {
  return (
    <main className="flex min-h-dvh items-center justify-center bg-background p-4 text-foreground">
      <Card className="card-surface w-full max-w-md p-6 text-center">
        <h1 className="text-lg font-semibold">暂无访问权限</h1>
        <p className="mt-2 text-sm text-muted-foreground">
          当前 AMP 账号尚未获得 DoOps 对应页面或角色的授权，请联系管理员在 AMP 权限工作区分配角色后重试。
        </p>
        <div className="mt-5 flex justify-center gap-3">
          <Link
            href="/console"
            className="inline-flex h-9 items-center justify-center rounded-md bg-primary px-4 text-sm font-medium text-primary-foreground transition-colors hover:opacity-90"
          >
            返回登录
          </Link>
        </div>
      </Card>
    </main>
  )
}
