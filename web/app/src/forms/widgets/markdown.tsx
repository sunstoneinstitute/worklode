import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { useParams } from "@tanstack/react-router"
import { api } from "@/api/client"
import { failure } from "@/api/queries"
import { FORM_TEXTAREA } from "@/components/ui/form-fields"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Textarea } from "@/components/ui/textarea"
import { Empty, QueryPart } from "@/components/view/page"
import type { Blocks } from "@/editor/BodyEditor"
import { BodyView } from "@/editor/BodyView"
import { type WidgetProps, asText, inputProps } from "./types"

/** Markdown as text, for a form under a project, with the server's own rendering of it beside it */
export function MarkdownWidget(props: WidgetProps) {
  const { projectId = "" } = useParams({ strict: false })
  const [tab, setTab] = useState("write")
  const text = asText(props.value)
  return (
    <Tabs value={tab} onValueChange={setTab}>
      <TabsList aria-label={`Write or preview: ${props.label}`}>
        <TabsTrigger value="write">Write</TabsTrigger>
        <TabsTrigger value="preview">Preview</TabsTrigger>
      </TabsList>
      {/* Stays on the page while hidden, so the field's label keeps its input */}
      <TabsContent value="write" forceMount className="data-[state=inactive]:hidden" tabIndex={-1}>
        <Textarea
          {...inputProps(props)}
          value={text}
          onChange={(event) => props.onChange(event.target.value)}
          placeholder={props.placeholder}
          className={`min-h-40 ${FORM_TEXTAREA}`}
        />
      </TabsContent>
      <TabsContent value="preview" className="min-h-40 rounded-md border border-divider-line/40 p-3">
        {text.trim() ? <Preview project={projectId} text={text} /> : <Empty>Nothing is written yet.</Empty>}
      </TabsContent>
    </Tabs>
  )
}

function Preview({ project, text }: { project: string; text: string }) {
  const preview = useQuery({
    queryKey: ["preview", project, text],
    gcTime: 0,
    queryFn: async () => {
      const { data, error, response } = await api.POST("/api/v1/projects/{id}/preview", { params: { path: { id: project } }, body: { body: text } })
      if (error) throw failure(error, response)
      return data.blocks ?? []
    },
  })
  return (
    <QueryPart query={preview} noun="the preview">
      {(blocks) => <BodyView blocks={blocks as Blocks} label="Preview" />}
    </QueryPart>
  )
}
