import { useEffect } from "react"
import { Outlet, useRouterState } from "@tanstack/react-router"
import { Header } from "@/components/Header"
import { MobileMenu } from "@/components/MobileMenu"
import { SessionNotice } from "@/components/SessionNotice"
import { Toaster } from "@/components/ui/sonner"
import { SkipLink } from "@/components/view/main"
import { useHeaderScroll } from "@/hooks/use-header-scroll"
import { useMobileMenu } from "@/hooks/use-mobile-menu"
import { dismissRefusals } from "@/lib/corner"
// The jump box (WL-REQ-1246)
import "@/jump.css"
import "@/jump.js"

/** What every page shares: the way past the header, the fixed header and the mobile menu. */
export function RootLayout() {
  const pathname = useRouterState({ select: (state) => state.location.pathname })
  useHeaderScroll(pathname)
  // What was refused on one page is no news on the next
  useEffect(() => () => dismissRefusals({ leaving: true }), [pathname])
  const menu = useMobileMenu(pathname)

  return (
    <>
      <SkipLink />
      <Header menuOpen={menu.open} onToggleMenu={menu.toggle} />
      <MobileMenu onNavigate={menu.close} />
      <Outlet />
      <Toaster />
      <SessionNotice />
    </>
  )
}
