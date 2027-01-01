import { Toaster as Sonner } from "sonner"
import { useHtmlDark } from "@/hooks/use-dark-mode"

/**
 * Where toasts appear (mounted once, in the root layout). Colors come from
 * the design tokens, so they follow dark mode. Inline styles, because
 * sonner's own stylesheet would win over utility classes. The theme colours
 * what the styles do not reach: the second line and the close button.
 */
export function Toaster() {
  return (
    <Sonner
      theme={useHtmlDark() ? "dark" : "light"}
      position="bottom-right"
      toastOptions={{
        style: {
          background: "var(--color-surface)",
          color: "var(--color-text-primary)",
          border: "none",
          borderRadius: "var(--radius-card)",
        },
      }}
    />
  )
}
