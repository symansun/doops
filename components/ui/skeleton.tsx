import type { HTMLAttributes } from "react"
import { cn } from "@/lib/core/cn"

export function Skeleton({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      data-slot="skeleton"
      className={cn("animate-pulse rounded-md bg-muted/75", className)}
      {...props}
    />
  )
}
