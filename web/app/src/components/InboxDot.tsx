import { cn } from "cn"

/** Something is waiting in the inbox (WL-REQ-333). The link it sits in says so in its label. */
export function InboxDot({ className }: { className?: string }) {
  return <span aria-hidden="true" data-inbox-dot className={cn("size-2 rounded-full bg-[var(--color-accent-warn)]", className)} />
}
