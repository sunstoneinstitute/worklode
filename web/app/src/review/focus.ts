/** Focuses a row's button, which is where a closed form or a settled thread leaves the reader */
export function focusRow(domId: string, row: number) {
  document.getElementById(`${domId}-r${row}`)?.querySelector("button")?.focus()
}
