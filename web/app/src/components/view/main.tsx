import type { ReactNode } from "react"

const ID = "main-content"

/** A page's one `<main>`, where "Skip to content" goes. A page with an `<h1>` and nothing unusual uses `Page`, which draws it. */
export function Main({ className, children }: { className?: string; children: ReactNode }) {
  return (
    <main id={ID} tabIndex={-1} className={`outline-none ${className ?? ""}`}>
      {children}
    </main>
  )
}

/** Puts the keyboard at the start of the page, where nothing else has a better claim to it */
export function focusMain() {
  document.getElementById(ID)?.focus({ preventScroll: true })
}

/** The first stop of the Tab key on every page: past the header and the project's toolbar, to the page itself */
export function SkipLink() {
  return (
    <a
      href={`#${ID}`}
      onClick={(event) => {
        // The address stays the page's own: its fragment names a section to open
        event.preventDefault()
        focusMain()
        window.scrollTo(0, 0)
      }}
      className="fixed top-2 left-2 z-60 -translate-y-20 rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground no-underline focus:translate-y-0 focus-visible:ring-3 focus-visible:ring-ring/50"
    >
      Skip to content
    </a>
  )
}
