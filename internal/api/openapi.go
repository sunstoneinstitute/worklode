package api

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/swaggest/jsonschema-go"
	"github.com/swaggest/openapi-go"
	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sunstoneinstitute/worklode/internal/buildinfo"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// routeDoc is what the OpenAPI document says about one /api/v1 route, next
// to the routeGuard that says who may call it. Both tables key on the same
// ServeMux pattern; buildOpenAPI refuses a route that is in one and not the
// other, and registerRoutes runs it, so the document cannot drift from the
// router.
type routeDoc struct {
	// summary is one imperative line: "List the tasks of a project".
	summary string
	// request is the zero value of the JSON body type the handler passes to
	// readJSON or readOptionalJSON (model.CreateTaskInput{}); nil when the
	// route takes no body.
	request any
	// requestContentType overrides application/json for a raw body
	// (uploadBlob: application/octet-stream). request is nil then.
	requestContentType string
	// responses maps each status the handler writes to the zero value it
	// passes to writeJSON: the success status (model.Task{}, []model.Task{})
	// and any error status that has its own body type (409
	// ClaimConflictResponse on POST .../claim); nil for an empty body (204).
	responses map[int]any
	// responseContentType overrides application/json for every response
	// (text/event-stream, application/gzip); the structure is nil then.
	responseContentType string
	// params is the zero value of the route's internal/model params struct —
	// the query parameters the handler decodes with readQuery and the client
	// encodes with withParams. nil for a route that reads none.
	params any
}

// routeDocs is every /api/v1 route's descriptor, merged from the files
// whose handlers serve them. mergeRouteDocs panics on a pattern two maps both
// claim.
var routeDocs = mergeRouteDocs(
	activityRouteDocs, adminRouteDocs, agentsessionRouteDocs, approvalRouteDocs,
	approvalflowRouteDocs, assignRouteDocs, blobRouteDocs, blobgcRouteDocs,
	branchrulesRouteDocs, briefRouteDocs, checklistRouteDocs, cockpitRouteDocs, crewRouteDocs,
	decisionRouteDocs, deliverableRouteDocs, deliveryRouteDocs, docRouteDocs, docDraftRouteDocs, docPageRouteDocs, escalateRouteDocs,
	eventRouteDocs, eventstreamRouteDocs, governedbyRouteDocs, graphRouteDocs,
	hierarchyRouteDocs, instructionRouteDocs, jumpRouteDocs,
	ladderRouteDocs, lifecycleRouteDocs, mergedtaskRouteDocs, mergesRouteDocs, milestoneRouteDocs,
	openapiRouteDocs, overviewRouteDocs, probeRouteDocs, progressRouteDocs,
	projectionRouteDocs, projectsettingRouteDocs, rallyRouteDocs,
	reconcileRouteDocs, referenceRouteDocs, reviewRouteDocs, reviewchangeRouteDocs, replanRouteDocs, ruleRouteDocs,
	ruleedgeRouteDocs, rulesupersedeRouteDocs, setupRouteDocs,
	searchRouteDocs, secretRouteDocs, skillRouteDocs, softdeleteRouteDocs,
	taskRouteDocs, taskPageRouteDocs, termRouteDocs, taskblockerRouteDocs, tasktokenRouteDocs,
	timelineRouteDocs, summaryRouteDocs, projectDocumentRouteDocs, projectActivityRouteDocs,
	ideaRouteDocs, intakeRouteDocs, signoffRouteDocs, stageRouteDocs,
	homeRouteDocs, morningbriefRouteDocs, inboxRouteDocs,
	ideaFindingRouteDocs, inlinerefsRouteDocs, renameRouteDocs, bodylocksRouteDocs, bodyblocksRouteDocs,
)

// openapiRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var openapiRouteDocs = map[string]routeDoc{
	"GET /api/v1/openapi.json": {
		summary:   "Describe this API as an OpenAPI 3.1 document",
		responses: map[int]any{http.StatusOK: map[string]any{}},
	},
}

func mergeRouteDocs(parts ...map[string]routeDoc) map[string]routeDoc {
	out := map[string]routeDoc{}
	for _, p := range parts {
		for pattern, d := range p {
			if _, dup := out[pattern]; dup {
				panic(fmt.Sprintf("routeDocs: %q is documented twice", pattern))
			}
			out[pattern] = d
		}
	}
	return out
}

const openAPISecurity = "bearerToken"

// openAPICookieSecurity names the web session cookie as an alternative to
// openAPISecurity on routes that accept it (sessionOnly routes accept only
// this one).
const openAPICookieSecurity = "sessionCookie"

// servedOpenAPI is the document every NewServer serves, built once per process.
// Its inputs are package-level tables, and the schema reflection is slow
// enough under -race that rebuilding it per server dominated test time.
var servedOpenAPI = sync.OnceValues(func() ([]byte, error) {
	return buildOpenAPI(routeGuards, routeDocs)
})

// buildOpenAPI renders the OpenAPI 3.1 document for every /api/v1 route in
// guards. It errors on a /api/v1 guard with no descriptor and on a descriptor
// with no guard, naming each pattern.
func buildOpenAPI(guards map[string]routeGuard, docs map[string]routeDoc) ([]byte, error) {
	var undocumented, unrouted []string
	for pattern := range guards {
		if _, ok := docs[pattern]; isAPIPattern(pattern) && !ok {
			undocumented = append(undocumented, pattern)
		}
	}
	for pattern := range docs {
		if _, ok := guards[pattern]; !ok || !isAPIPattern(pattern) {
			unrouted = append(unrouted, pattern)
		}
	}
	if len(undocumented) > 0 || len(unrouted) > 0 {
		slices.Sort(undocumented)
		slices.Sort(unrouted)
		var msg []string
		if len(undocumented) > 0 {
			msg = append(msg, fmt.Sprintf("%d /api/v1 routes have no routeDocs entry: %s",
				len(undocumented), strings.Join(undocumented, ", ")))
		}
		if len(unrouted) > 0 {
			msg = append(msg, fmt.Sprintf("%d routeDocs entries name no /api/v1 route: %s",
				len(unrouted), strings.Join(unrouted, ", ")))
		}
		return nil, fmt.Errorf("openapi: %s", strings.Join(msg, "; "))
	}

	r := openapi31.NewReflector()
	// Every schema is an internal/model type; drop the package prefix
	// swaggest adds so model.Task is #/components/schemas/Task.
	r.DefaultOptions = append(r.DefaultOptions, jsonschema.StripDefinitionNamePrefix("Model"), tableContentOverride)
	r.Spec.Info.Title = "Worklode API"
	r.Spec.Info.Version = buildinfo.Version
	r.Spec.SetHTTPBearerTokenSecurity(openAPISecurity, "wl_ + 40 hex",
		"A worklode token (bootstrap, minted, or task-scoped).")
	r.Spec.SetAPIKeySecurity(openAPICookieSecurity, sessionCookieName, openapi.InCookie,
		"The web session cookie set by /auth/callback.")

	for _, pattern := range slices.Sorted(maps.Keys(docs)) {
		doc := docs[pattern]
		method, path, _ := strings.Cut(pattern, " ")
		oc, err := r.NewOperationContext(method, path)
		if err != nil {
			return nil, fmt.Errorf("openapi: %s: %w", pattern, err)
		}
		oc.SetSummary(doc.summary)
		if p := pathStruct(path); p != nil {
			oc.AddReqStructure(p)
		}
		if doc.params != nil {
			if f, ok := pathTagged(doc.params); ok {
				return nil, fmt.Errorf("openapi: %s: params field %s has a path tag; path parameters come from the pattern", pattern, f)
			}
			oc.AddReqStructure(doc.params)
		}
		if doc.request != nil {
			oc.AddReqStructure(doc.request)
		} else if doc.requestContentType != "" {
			oc.AddReqStructure(nil, openapi.WithContentType(doc.requestContentType))
		}
		for _, code := range slices.Sorted(maps.Keys(doc.responses)) {
			opts := []openapi.ContentOption{openapi.WithHTTPStatus(code)}
			if doc.responseContentType != "" {
				opts = append(opts, openapi.WithContentType(doc.responseContentType))
			}
			oc.AddRespStructure(doc.responses[code], opts...)
		}
		oc.AddRespStructure(model.ErrorResponse{}, func(cu *openapi.ContentUnit) {
			cu.IsDefault = true
			cu.Description = "Any non-2xx answer"
		})
		switch g := guards[pattern]; {
		case g.perm == permPublic:
			// No security.
		case g.session:
			oc.AddSecurity(openAPICookieSecurity)
		default:
			// Two separate calls register alternatives, not a combined requirement.
			oc.AddSecurity(openAPISecurity)
			oc.AddSecurity(openAPICookieSecurity)
		}
		if err := r.AddOperation(oc); err != nil {
			return nil, fmt.Errorf("openapi: %s: %w", pattern, err)
		}
		if method == http.MethodDelete && doc.request != nil {
			body, err := requestBody(r, doc.request)
			if err != nil {
				return nil, fmt.Errorf("openapi: %s: %w", pattern, err)
			}
			r.Spec.Paths.MapOfPathItemValues[path].Delete.RequestBody = body
		}
	}
	if err := addTableTypes(r); err != nil {
		return nil, err
	}
	return r.Spec.MarshalJSON()
}

var editorBlockType = reflect.TypeOf(model.EditorBlock{})

// tableContentOverride makes EditorBlock.content a oneOf of inline content
// and a tableContent. EditorBlock.MarshalJSON writes TableContent there for a
// table block (WL-REQ-1867), but the struct only carries Content, so
// reflection alone documents the inline-content shape for every block.
var tableContentOverride = jsonschema.InterceptProp(
	func(p jsonschema.InterceptPropParams) error {
		if !p.Processed || p.Name != "content" || p.ParentSchema == nil || p.ParentSchema.ReflectType != editorBlockType {
			return nil
		}
		inline := *p.PropertySchema
		table := (&jsonschema.Schema{}).WithRef(componentsSchemasPrefix + "TableContent").ToSchemaOrBool()
		*p.PropertySchema = *(&jsonschema.Schema{}).WithOneOf(inline.ToSchemaOrBool(), table)
		return nil
	})

const componentsSchemasPrefix = "#/components/schemas/"

// addTableTypes puts TableContent, TableRow and TableCell into components,
// since no route reflects them directly.
func addTableTypes(r *openapi31.Reflector) error {
	root, err := r.Reflect(model.TableContent{},
		jsonschema.DefinitionsPrefix(componentsSchemasPrefix), jsonschema.RootRef)
	if err != nil {
		return fmt.Errorf("openapi: table types: %w", err)
	}
	// The root is TableContent itself, a $ref into its own definitions.
	for name, d := range root.Definitions {
		sm, err := d.ToSimpleMap()
		if err != nil {
			return fmt.Errorf("openapi: table types: %w", err)
		}
		r.Spec.ComponentsEns().WithSchemasItem(name, sm)
	}
	return nil
}

// requestBody reflects request as a POST body on a scratch path and returns
// it. swaggest drops the body of a DELETE, and forcing it through
// openapi.RequestBodyEnforcer would need a wrapper type whose name leaks into
// the schema $ref.
func requestBody(r *openapi31.Reflector, request any) (*openapi31.RequestBodyOrReference, error) {
	const scratch = "/__request_body"
	oc, err := r.NewOperationContext(http.MethodPost, scratch)
	if err != nil {
		return nil, err
	}
	oc.AddReqStructure(request)
	if err := r.AddOperation(oc); err != nil {
		return nil, err
	}
	body := r.Spec.Paths.MapOfPathItemValues[scratch].Post.RequestBody
	delete(r.Spec.Paths.MapOfPathItemValues, scratch)
	return body, nil
}

// pathStruct builds the struct swaggest reads path parameters from: one
// exported string field per {segment} of path (tag path:"name"), named P0..;
// only the tags matter. It returns nil when path has no parameters.
func pathStruct(path string) any {
	var fields []reflect.StructField
	str := reflect.TypeFor[string]()
	for _, seg := range strings.Split(path, "/") {
		if name, ok := strings.CutPrefix(seg, "{"); ok {
			name = strings.TrimSuffix(name, "}")
			fields = append(fields, reflect.StructField{
				Name: fmt.Sprintf("P%d", len(fields)), Type: str,
				Tag: reflect.StructTag(fmt.Sprintf(`path:%q`, name)),
			})
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return reflect.New(reflect.StructOf(fields)).Elem().Interface()
}

// pathTagged returns the name of the first field of params that carries a
// path tag.
func pathTagged(params any) (string, bool) {
	t := reflect.TypeOf(params)
	for i := range t.NumField() {
		if _, ok := t.Field(i).Tag.Lookup("path"); ok {
			return t.Field(i).Name, true
		}
	}
	return "", false
}

// isAPIPattern reports whether pattern is a /api/v1 route: method, space,
// then a path under /api/v1/.
func isAPIPattern(pattern string) bool {
	_, path, _ := strings.Cut(pattern, " ")
	return strings.HasPrefix(path, "/api/v1/")
}

// serveOpenAPI answers GET /api/v1/openapi.json with the document
// registerRoutes built at boot.
func (s *server) serveOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(s.openapiJSON)
}
