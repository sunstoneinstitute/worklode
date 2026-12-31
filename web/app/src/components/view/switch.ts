/**
 * The look of a switch between the texts one page can show, on `switchClass`
 * around choices of `choiceClass`. The current choice has an outline, so it
 * does not rest on colour, and takes its look from the attribute that tells
 * assistive technology: `aria-current` on a link, `aria-pressed` on a button.
 */
export const switchClass = "flex w-fit flex-wrap rounded-2xl bg-muted p-0.5"

export const choiceClass =
  "cursor-pointer rounded-full border border-transparent px-2.5 py-0.5 font-medium text-text-primary/75 no-underline hover:text-text-primary dark:hover:text-text-primary aria-[current=true]:border-input aria-[current=true]:bg-card aria-[current=true]:text-text-primary aria-pressed:border-input aria-pressed:bg-card aria-pressed:text-text-primary"
