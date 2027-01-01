import { Outlet, useRouterState } from "@tanstack/react-router"
import { Header } from "@/components/Header"
import { MobileMenu } from "@/components/MobileMenu"
import { Toaster } from "@/components/ui/sonner"
import { SkipLink } from "@/components/view/main"
import { useHeaderScroll } from "@/hooks/use-header-scroll"
import { useMobileMenu } from "@/hooks/use-mobile-menu"
// The jump box, shared with the templ cockpit (WL-REQ-1246)
import "../../../../internal/ui/assets/jump.css"
import "../../../../internal/ui/assets/jump.js"

/** What every page shares: the way past the header, the fixed header and the mobile menu. */
export function RootLayout() {
  const pathname = useRouterState({ select: (state) => state.location.pathname })
  useHeaderScroll(pathname)
  const menu = useMobileMenu(pathname)

  return (
    <>
      <SkipLink />
      <Header menuOpen={menu.open} onToggleMenu={menu.toggle} />
      <MobileMenu onNavigate={menu.close} />
      <Outlet />
      <Toaster />
    </>
  )
}
