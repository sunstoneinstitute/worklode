import type { CSSProperties } from "react"
import { Toaster as Sonner } from "sonner"
import { useHtmlDark } from "@/hooks/use-dark-mode"
import { useMediaQuery } from "@/hooks/use-media-query"

/**
 * Where toasts appear (mounted once, in the root layout). Colors come from
 * the design tokens, so they follow dark mode. Inline styles, because
 * sonner's own stylesheet would win over utility classes. The theme colours
 * what the styles do not reach: the second line and the close button.
 *
 * On a phone, where sonner makes a toast as wide as the screen, they appear
 * under the header: at the bottom one would cover a form's Save button.
 */
export function Toaster() {
  return (
    <Sonner
      theme={useHtmlDark() ? "dark" : "light"}
      // The outline of the close button, which is a control (WL-REQ-1761)
      style={{ "--normal-border": "var(--input)" } as CSSProperties}
      position={useMediaQuery("(max-width: 600px)") ? "top-center" : "bottom-right"}
      mobileOffset={{ top: "calc(var(--spacing) * 15)" }}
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
