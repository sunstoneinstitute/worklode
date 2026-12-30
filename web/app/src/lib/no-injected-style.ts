/**
 * Stands in for `react-style-singleton` (vite.config.ts). While a menu, a
 * select or a dialog is open, Radix's scroll lock adds a `<style>` through it.
 * The server's policy refuses that element (WL-REQ-1304), and its text holds
 * the measured width of the scroll bar, so no hash can name it. index.css has
 * the one rule the lock needs, on `body[data-scroll-locked]`.
 */
export function styleSingleton() {
  return () => null
}
