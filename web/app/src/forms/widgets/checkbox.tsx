import { type WidgetProps, inputProps } from "./types"

/** A boolean field. FormField puts its label beside it. */
export function CheckboxWidget(props: WidgetProps) {
  return (
    <input
      {...inputProps(props)}
      type="checkbox"
      checked={props.value === true}
      onChange={(event) => props.onChange(event.target.checked)}
      className="mt-0.5 size-4 shrink-0 accent-highlight outline-none focus-visible:ring-3 focus-visible:ring-ring/50"
    />
  )
}
