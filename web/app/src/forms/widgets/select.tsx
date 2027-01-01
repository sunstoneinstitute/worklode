import { FORM_SELECT_TRIGGER } from "@/components/ui/form-fields"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { type WidgetProps, asText, inputProps } from "./types"

// Radix Select can't use "" as an item's value, so a choice stored as "" has a stand-in
const EMPTY = "__empty__"

/** The schema's oneOf: `const` is stored, `title` is shown */
export function SelectWidget(props: WidgetProps) {
  const options = props.schema.oneOf ?? []
  const value = asText(props.value)
  return (
    <Select
      value={value === "" && options.some((option) => option.const === "") ? EMPTY : value}
      onValueChange={(next) => props.onChange(next === EMPTY ? "" : next)}
    >
      <SelectTrigger {...inputProps(props)} className={FORM_SELECT_TRIGGER}>
        <SelectValue placeholder={props.placeholder ?? "Choose…"} />
      </SelectTrigger>
      <SelectContent>
        {options.map((option) => (
          <SelectItem key={option.const} value={option.const || EMPTY}>
            {option.title}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}
