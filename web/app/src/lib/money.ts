/** A stored decimal amount to two places. Spend under half a cent says so, because "0.00" would read as free. */
export function formatAmount(amount: string | undefined) {
  const value = Number(amount || 0)
  if (Number.isNaN(value)) return amount ?? ""
  if (value > 0 && value < 0.005) return "<0.01"
  return value.toLocaleString("en-GB", { minimumFractionDigits: 2, maximumFractionDigits: 2 })
}

/** A count in the thousands or millions, by its size: 1.2K, 11.8M */
export function formatCount(count: number) {
  return count.toLocaleString("en-US", { notation: "compact", maximumFractionDigits: 1 })
}
