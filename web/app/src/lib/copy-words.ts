import { toast } from "sonner"

/** Puts what somebody wrote on their clipboard, and says whether that worked */
export async function copyWords(words: { text: string }[]) {
  try {
    await navigator.clipboard.writeText(words.map((w) => w.text).join("\n\n"))
    toast.success("Copied")
  } catch {
    toast.error("It could not be copied. Select the text and copy it yourself.")
  }
}
