import routes from "@/routes.json"

// The SPA's routes as one regex, "$param" matching one segment (WL-REQ-1305)
const APP_PATH = new RegExp(`^(?:${routes.map((route) => (route === "/" ? "/" : route.replace(/\$\w+/g, "[^/]+"))).join("|")})$`)

/**
 * Whether the SPA renders this link itself. Everything else (a bare `/<ref>`
 * or `/docs/<ref>`, `/blob/`, another host) is a full page load, which the
 * server answers or redirects.
 */
export function isAppPath(href: string) {
  return href.startsWith("/") && !href.startsWith("//") && APP_PATH.test(href.split(/[?#]/)[0].replace(/(.)\/$/, "$1"))
}
