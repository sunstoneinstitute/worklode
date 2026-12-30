// Package api implements the lode HTTP server: bearer-token auth, JSON task
// endpoints, and Prometheus metrics. Handlers stay thin — parse/validate,
// call store functions through RecordEvent, map errors, respond.
package api

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/pprof"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/swaggest/form/v5"
	sdklog "go.opentelemetry.io/otel/sdk/log"

	"github.com/sunstoneinstitute/worklode/internal/archive"
	"github.com/sunstoneinstitute/worklode/internal/blobstore"
	"github.com/sunstoneinstitute/worklode/internal/corpusindex"
	"github.com/sunstoneinstitute/worklode/internal/embed"
	"github.com/sunstoneinstitute/worklode/internal/eventbus"
	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/graphserver"
	"github.com/sunstoneinstitute/worklode/internal/hooks"
	"github.com/sunstoneinstitute/worklode/internal/indexer"
	"github.com/sunstoneinstitute/worklode/internal/inlineref"
	"github.com/sunstoneinstitute/worklode/internal/mcp"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/oidc"
	"github.com/sunstoneinstitute/worklode/internal/otlp"
	"github.com/sunstoneinstitute/worklode/internal/overview"
	"github.com/sunstoneinstitute/worklode/internal/reconcile"
	"github.com/sunstoneinstitute/worklode/internal/review"
	"github.com/sunstoneinstitute/worklode/internal/skillsync"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/storederive"
	"github.com/sunstoneinstitute/worklode/internal/tokencrypt"
	"github.com/sunstoneinstitute/worklode/internal/typesafe"
	"github.com/sunstoneinstitute/worklode/internal/watcher"
)

// Config carries server configuration. The webhook secrets and cluster/env
// map are consumed by the /hooks/github, /hooks/flux, /hooks/catalog,
// /hooks/ci, /hooks/pipeline and /hooks/cms endpoints.
type Config struct {
	BootstrapToken        string            `env:"LODE_BOOTSTRAP_TOKEN"` // create the first admin actor if the store is empty
	GitHubWebhookSecret   string            `env:"LODE_GITHUB_WEBHOOK_SECRET"`
	FluxWebhookSecret     string            `env:"LODE_FLUX_WEBHOOK_SECRET"`
	CatalogWebhookSecret  string            `env:"LODE_CATALOG_WEBHOOK_SECRET"`
	CIWebhookSecret       string            `env:"LODE_CI_WEBHOOK_SECRET"`
	PipelineWebhookSecret string            `env:"LODE_PIPELINE_WEBHOOK_SECRET"`
	CMSWebhookSecret      string            `env:"LODE_CMS_WEBHOOK_SECRET"`
	ClusterEnvMap         map[string]string // LODE_CLUSTER_ENV_MAP: cluster name -> environment

	// InstanceEnv (LODE_INSTANCE_ENV) is which kind of instance this is: "dev"
	// or "prod", nothing else, empty meaning prod (WL-REQ-22). It is not
	// ClusterEnvMap, which describes the deployments worklode observes. Today
	// it decides only whether a delete must carry a justification (WL-REQ-117).
	// NewServer normalises and validates it, so an unrecognised value fails
	// the boot rather than being read as either answer.
	InstanceEnv string

	// BranchTemplate (LODE_BRANCH_TEMPLATE) renders the task-branch names the
	// server hands out and correlates pushes by; empty means
	// store.DefaultBranchTemplate. An invalid template fails NewServer.
	BranchTemplate string `env:"LODE_BRANCH_TEMPLATE"`

	// IntakeProject (LODE_INTAKE_PROJECT) is the project sharing an idea mints
	// its intake task in (WL-REQ-1799). Empty means no intake project. A set
	// id naming no project fails NewServer.
	IntakeProject string `env:"LODE_INTAKE_PROJECT"`

	// OIDC/SSO. The feature is off unless OIDCIssuer and OIDCClientID are both
	// set; unset behaves exactly as before. SessionSecret is required when OIDC
	// is enabled (Plan 2's web sessions sign cookies with it). PublicURL is the
	// external base URL used to build the web callback redirect URI.
	OIDCIssuer   string `env:"LODE_OIDC_ISSUER"`
	OIDCClientID string `env:"LODE_OIDC_CLIENT_ID"`
	PublicURL    string `env:"LODE_PUBLIC_URL"`
	// MCPPublicURL (LODE_MCP_PUBLIC_URL) is a second base URL MCP clients
	// reach the server at; it may carry a path prefix (WL-REQ-1841). Needs OIDC.
	MCPPublicURL  string `env:"LODE_MCP_PUBLIC_URL"`
	SessionSecret string `env:"LODE_SESSION_SECRET"`

	// WebOpen (LODE_WEB_OPEN) permits the web UI to serve anonymous callers on
	// an instance with *no* login provider configured — the local stack and
	// CI. It is ignored when OIDC is configured: the opt-in is about the
	// absence of a provider, never about weakening one that exists. Without
	// it, an instance with no provider refuses to serve any web page rather
	// than serving the whole cockpit to anyone who can reach the port.
	WebOpen bool // LODE_WEB_OPEN

	// GitHub App auth. Enabled only when GitHubClientID and GitHubClientSecret
	// are both set; independent of the OIDC feature. PublicURL and
	// SessionSecret (above) are shared and required when this is enabled.
	GitHubClientID     string `env:"LODE_GITHUB_APP_CLIENT_ID"`
	GitHubClientSecret string `env:"LODE_GITHUB_APP_CLIENT_SECRET"`
	TokenEncKey        string `env:"LODE_TOKEN_ENC_KEY"` // hex-encoded 32 bytes

	// GitHub App installation auth, used to discover a newly mapped repo's
	// delivery profile (see discoverDoneState). Independent of the login flow
	// above and optional: with either field empty, discovery is skipped and a
	// repo mapping keeps its default done_state. GitHubAppPrivateKey is secret
	// PEM — like the other secrets here it is only ever consumed, never logged
	// and never served.
	GitHubAppID         string `env:"LODE_GITHUB_APP_ID"`
	GitHubAppPrivateKey string `env:"LODE_GITHUB_APP_PRIVATE_KEY"`

	// SecretsCatalogPath (LODE_SECRETS_CATALOG_PATH) points at the org
	// secrets catalog TOML (a mounted Secret, projected per environment by an
	// ExternalSecret and mounted optional). Empty — or an absent file, in an
	// environment with no catalog — disables the endpoint (404). It maps
	// names to op:// refs and holds no values, but vault/item names are
	// mildly sensitive, so it is only ever served authenticated.
	SecretsCatalogPath string `env:"LODE_SECRETS_CATALOG_PATH"`

	// ApprovalFlowsDir (LODE_APPROVAL_FLOWS_DIR) holds instance approval-flow
	// overrides as *.json, layered over the shipped defaults by flow name
	// (WL-REQ-124). Empty means defaults only. An unreadable or invalid file
	// there fails the boot: it changes what the server demands of a review,
	// so a typo must not be read as a weaker requirement.
	ApprovalFlowsDir string `env:"LODE_APPROVAL_FLOWS_DIR"`

	// PlanTokensSoft and PlanTokensHard (LODE_PLAN_TOKENS_SOFT,
	// LODE_PLAN_TOKENS_HARD) bound a plan document's body (S6, S19): past
	// the soft budget lode doc add/edit prints a warning, past the hard
	// ceiling the write is refused. Empty means the planBudget defaults
	// (32000, 64000). Strings because setEnvTaggedFields fills strings
	// only; parsed in planBudget. A project's plan_tokens_soft /
	// plan_tokens_hard setting overrides either bound (planBudgetFor).
	PlanTokensSoft string `env:"LODE_PLAN_TOKENS_SOFT"`
	PlanTokensHard string `env:"LODE_PLAN_TOKENS_HARD"`

	// OTLPUpstream is the cluster otel-gateway base URL the ingest route
	// relays each stored log batch to, and OTLPUpstreamToken the bearer it
	// presents (WL-REQ-1236). Both empty disables forwarding, which is the
	// local development default: batches are still stored, nothing leaves
	// the process.
	OTLPUpstream      string `env:"LODE_OTLP_UPSTREAM"`
	OTLPUpstreamToken string `env:"LODE_OTLP_UPSTREAM_TOKEN"`

	// SkillSources configures org skill source repos, comma-separated
	// "owner/repo@ref:glob" entries. LODE_SKILL_SOURCES. Requires the GitHub
	// App to be configured. Unset: skill sync off.
	SkillSources string `env:"LODE_SKILL_SOURCES"`
	// DisableSkillMatching (LODE_DISABLE_SKILL_MATCHING) turns off retrieval
	// in skillMatches: no embedding call, no search query, pins only. Kill
	// switch for a slow or misbehaving embedding provider, since every
	// skillMatches caller — the task brief above all, on the hot path of
	// starting work — blocks on it.
	DisableSkillMatching bool
	// EmbeddingURL is a full OpenAI-compatible embeddings endpoint URL —
	// in the default deployment a CPU sidecar, not a third-party API
	// (WL-REQ-254). Unset: no dense arm, so search runs lexical-only and
	// recommendations run pins plus lexical matches (WL-REQ-250).
	EmbeddingURL string `env:"LODE_EMBEDDING_URL"`
	// EmbeddingModel names the model sent to EmbeddingURL.
	EmbeddingModel string `env:"LODE_EMBEDDING_MODEL"`
	// EmbeddingContextTokens is the model's context window in tokens, required
	// whenever EmbeddingModel is set (WL-REQ-257). The chunk budget derives from
	// it. A string because setEnvTaggedFields fills strings only; parsed in
	// embeddingBudget.
	EmbeddingContextTokens string `env:"LODE_EMBEDDING_CONTEXT_TOKENS"`
	// EmbeddingAPIKey authenticates against EmbeddingURL.
	EmbeddingAPIKey string `env:"LODE_EMBEDDING_API_KEY"`
	// EmbeddingQueryPrefix and EmbeddingDocumentPrefix are the model's
	// asymmetric task instructions (WL-REQ-254), prepended per role. Both unset
	// is correct for a symmetric model and wrong for EmbeddingGemma, where
	// the mismatch costs retrieval quality silently rather than erroring.
	EmbeddingQueryPrefix    string `env:"LODE_EMBEDDING_QUERY_PREFIX"`
	EmbeddingDocumentPrefix string `env:"LODE_EMBEDDING_DOCUMENT_PREFIX"`
	// QueryEmbeddingURL overrides EmbeddingURL for the three query-time
	// embedding calls (search, skill recommend, task-brief skill matching)
	// only. Unset: queries share the document/indexer provider's endpoint,
	// today's behavior. Two CPU-bound TEI sidecars serving the same model
	// let a large indexer batch and an interactive query resolve on
	// separate queues instead of head-of-line-blocking each other
	// (deploy/base/embeddings-query.yaml).
	QueryEmbeddingURL string `env:"LODE_QUERY_EMBEDDING_URL"`
	// IndexInterval is how often the corpus convergence loop runs
	// (LODE_INDEX_INTERVAL, default indexer.DefaultInterval). The loop runs
	// with or without an embedding provider — with none it still writes the
	// chunk text the lexical arm needs (WL-REQ-260, WL-REQ-261) — but only when the
	// caller passes a BackgroundCtx.
	IndexInterval time.Duration

	// TypeSafe for the jev classifier (WL-REQ-1857). Without TypeSafeAPIKey
	// a classify request fails as unconfigured and nothing else changes.
	// TypeSafeModel empty means inlineref.JevModel; TypeSafeURL overrides the
	// API base for tests, empty means typesafe.DefaultBaseURL.
	TypeSafeAPIKey string `env:"LODE_TYPESAFE_API_KEY"`
	TypeSafeModel  string `env:"LODE_TYPESAFE_MODEL"`
	TypeSafeURL    string `env:"LODE_TYPESAFE_URL"`

	// Blob storage (WL-SPEC-78). Off unless BlobEndpoint and BlobBucket are
	// both set: uploads then return 501 and every other surface behaves
	// exactly as before, so a local docker-compose stack needs no bucket.
	// Once they are set the access and secret keys are required too, and a
	// missing one fails the boot rather than 502ing every blob operation.
	BlobEndpoint  string `env:"LODE_BLOB_ENDPOINT"` // e.g. https://hel1.your-objectstorage.com
	BlobBucket    string `env:"LODE_BLOB_BUCKET"`
	BlobRegion    string `env:"LODE_BLOB_REGION"`
	BlobAccessKey string `env:"LODE_BLOB_ACCESS_KEY"`
	BlobSecretKey string `env:"LODE_BLOB_SECRET_KEY"`
	BlobSpoolDir  string `env:"LODE_BLOB_SPOOL_DIR"` // empty means os.TempDir()

	// BlobStoreForTest injects a blobstore.Store directly, bypassing the
	// S3 construction above. Tests only; production sets BlobEndpoint.
	BlobStoreForTest blobstore.Store

	// MaxBlobBytesForTest lowers the upload cap from maxBlobBytes. Tests
	// only, and deliberately not an operator knob: 100 MiB is WL-REQ-230's
	// number, and a test that wants to see the 413 should not have to spool
	// 100 MiB to prove it. Zero means the real cap.
	MaxBlobBytesForTest int64

	// SkillFetchForTest injects the repo-tarball fetch skill sync uses,
	// replacing githubauth.AppAuth.Tarball and the GitHub App credentials it
	// needs. Tests only; production sets GitHubAppID/GitHubAppPrivateKey.
	// It is what lets an out-of-package test (e2e) put a skill in the
	// registry through POST /api/v1/skills/sync — the only public surface
	// that creates one — without a GitHub App and a stubbed api.github.com.
	SkillFetchForTest skillsync.FetchFunc

	// WebAppForTest injects the SPA's build output, bypassing webapp.FS(). Nil
	// means webapp.FS(). Used by newTwoHostServer's withWebApp option
	// (router_host_test.go) so SPA tests don't depend on a real `pnpm build`.
	WebAppForTest fs.FS

	// GitHubAPIForTest is the REST base the GitHub App calls, replacing
	// githubAPIBase. Tests only: it lets e2e see the merge status posts.
	GitHubAPIForTest string

	// BackgroundCtx governs goroutines NewServer starts on its own (boot
	// skill sync, webhook-triggered skill syncs) — not any HTTP request.
	// Defaults to context.Background() when nil, so background syncs run
	// unbounded and are never cancelled; pass the process's shutdown context
	// (e.g. the one built around signal.NotifyContext in cmd/serve.go) to
	// have them abort on shutdown instead of outliving the server.
	//
	// Passing it non-nil is additionally what starts the doc-lifecycle
	// subscriber, which unlike the skill sync has no configuration of its own
	// to gate on.
	BackgroundCtx context.Context

	// EventPoll is how often the doc-lifecycle subscriber polls the log. Zero
	// takes eventbus's 1s default; e2e sets it low so the test does not wait
	// a second per step. Set, it is also the merge status loop's interval in
	// place of mergeStatusEvery.
	EventPoll time.Duration

	// ArchiveExporter is the OTLP log exporter the archive subscriber sends
	// events through (WL-REQ-1894). Nil, the case when no OTLP endpoint is
	// configured, means the subscriber is not started.
	ArchiveExporter sdklog.Exporter

	// EventRetention is the ordered TTL list the event retention sweep
	// applies (WL-REQ-1895). The sweep runs only with ArchiveExporter.
	EventRetention []store.RetentionRule

	// Graph is the knowledge-graph client, nil when LODE_GRAPHSERVER_URL is
	// unset; shared with the projector so one process has one client.
	//
	// A live client rather than a URL because serve.go already builds one for
	// the projector: the endpoint, its OAuth client credentials and their
	// token source are graphserver.FromEnv's business (WL-REQ-251), and
	// handing the server a URL would mean a second client with a second token
	// source against the same endpoint. Nil disables the graph-backed reads
	// (drift, gaps) and POST /api/v1/derive; the critical path is
	// backbone-authoritative and answers either way.
	Graph *graphserver.Client

	// Metrics is the registry the server registers its instruments on and
	// serves at /metrics on the admin handler. Nil (tests) gets a private
	// empty registry; serve.go passes the process-wide one, which also
	// carries the Go/process collectors and the store's instruments.
	Metrics *prometheus.Registry

	// MCPLode is the lode command tree the MCP lode tool runs (WL-REQ-1862).
	// serverapp passes internal/cmd's; unset (tests) leaves the tool out.
	MCPLode mcp.LodeCLI
}

// githubAPIBase is the public GitHub REST endpoint. A var, not a const, so
// tests can redirect it at a local server instead of reaching out to the
// real GitHub API (e.g. a boot-time skill sync triggered by NewServer).
var githubAPIBase = "https://api.github.com"

// newAppAuth builds the GitHub App client used for repo discovery, or nil when
// the app id and key are not both configured. An unusable key is a startup
// error, matching how NewServer treats every other secret: unset means the
// feature is off, malformed means the operator meant to enable it and the
// server must not start half-configured (cf. LODE_TOKEN_ENC_KEY, LODE_OIDC_*).
// Degrading here would look like a repo with no environments.
func newAppAuth(cfg Config) (*githubauth.AppAuth, error) {
	if cfg.GitHubAppID == "" || cfg.GitHubAppPrivateKey == "" {
		return nil, nil
	}
	key, err := githubauth.ParseAppPrivateKey([]byte(cfg.GitHubAppPrivateKey))
	if err != nil {
		return nil, fmt.Errorf("LODE_GITHUB_APP_PRIVATE_KEY: %w", err)
	}
	return &githubauth.AppAuth{AppID: cfg.GitHubAppID, Key: key, BaseURL: cmp.Or(cfg.GitHubAPIForTest, githubAPIBase)}, nil
}

type server struct {
	st  *store.Store
	cfg Config
	log *slog.Logger

	// mcpMetrics counts MCP OAuth requests (WL-REQ-1825); nil records nothing.
	mcpMetrics *mcp.Metrics

	// openapiJSON is the OpenAPI document registerRoutes builds at boot and
	// GET /api/v1/openapi.json serves.
	openapiJSON []byte

	// oidc is nil unless OIDC is configured (issuer + client id set). All SSO
	// routes 404 when it is nil.
	oidc *oidc.Verifier

	// gh and tokenCipher are nil unless the GitHub App OAuth client is
	// configured; reserved for the future account-link flow (WL-REQ-64).
	// Login never touches them — Keycloak is worklode's sole interactive
	// login provider (WL-RULE-46).
	gh          *githubauth.Client
	tokenCipher *tokencrypt.Cipher

	// appAuth is nil unless the GitHub App id and private key are configured;
	// when nil, addRepo skips done_state discovery.
	appAuth *githubauth.AppAuth

	// overview is WL-SPEC-82's read surface (see overview.go). Always non-nil:
	// the frontier and the critical path are computed from the backbone, so
	// they answer on an instance with no graph configured. cfg.Graph being
	// nil is what disables the graph-backed reads, inside the service.
	overview *overview.Service

	// repoReader is the pr-affects deriver's GitHub reader, nil when the
	// GitHub App is not configured (postDerive then refuses with 503). Built
	// once and shared: it caches one installation token per repo, so a run
	// over many PRs in one repo mints one token rather than one per read.
	repoReader *storederive.GitHubReader

	// hookMetrics is the webhook/replay instrument set (internal/hooks),
	// shared by the webhook handlers and POST /api/v1/reconcile's replay
	// call. Set in registerRoutes, right after hooks.NewMetrics(reg); every
	// *hooks.Metrics method is nil-safe (internal/hooks/metrics.go), so
	// callers don't need it non-nil.
	hookMetrics *hooks.Metrics

	// otlpMetrics and otlpForward serve POST /otlp/v1/logs (WL-REQ-1234,
	// WL-REQ-267). Both are set in registerRoutes; otlpForward stays nil when no
	// upstream is configured, which is what turns forwarding off — every
	// *otlp.Forwarder and *otlp.Metrics method is nil-safe.
	otlpMetrics *otlp.Metrics
	otlpForward *otlp.Forwarder
	// otlpLimit is the ingest route's per-actor budget (WL-863), also set
	// in registerRoutes.
	otlpLimit *otlp.Limiter

	// pollMetrics is engine 2's instrument set (internal/reconcile), used by
	// POST /api/v1/reconcile's poll call. Set in registerRoutes alongside
	// hookMetrics; every *reconcile.Metrics method is nil-safe.
	pollMetrics *reconcile.Metrics

	// reviewMetrics is the worklode_review_* set (WL-REQ-1327), set in
	// registerAPI; every *review.Metrics method is nil-safe.
	reviewMetrics *review.Metrics

	// embedder is nil unless an embedding provider is configured; recommend
	// then runs pins-only. queryEmbedder serves the three query-time call
	// sites (search, skill recommend, task-brief skill matching); it equals
	// embedder unless LODE_QUERY_EMBEDDING_URL points it at a second
	// instance. skillSyncer is nil unless skill sources are configured;
	// sync then 422s. skillSyncMu serializes concurrent sync requests
	// against the same source set. skillSyncPending records a trigger that
	// arrived while a sync was already running, so runSkillSync re-runs
	// once more instead of silently dropping it (see runSkillSync).
	embedder      embed.Provider
	queryEmbedder embed.Provider
	// typesafe and typesafeModel serve the jev classifier (WL-REQ-1857).
	typesafe      *typesafe.Client
	typesafeModel string
	// chunkBudget is the chunk sizing derived from EmbeddingContextTokens
	// (WL-REQ-257), passed to the indexer.
	chunkBudget      corpusindex.Budget
	skillSyncer      *skillsync.Syncer
	skillSources     []skillsync.Source
	skillSyncMu      sync.Mutex
	skillSyncPending atomic.Bool

	// planSoft and planHard are the instance plan token budget (S6, S19),
	// parsed from cfg.PlanTokensSoft/PlanTokensHard by planBudget at boot.
	// A project's plan_tokens_soft/plan_tokens_hard setting overrides either
	// bound per call (planBudgetFor).
	planSoft, planHard int

	// flows is the effective approval-flow set, read once at boot from the
	// embedded defaults plus cfg.ApprovalFlowsDir. Instance configuration, so
	// it never changes while the process runs.
	flows []model.ApprovalFlow

	// bgCtx governs background goroutines started by NewServer (boot sync,
	// webhook-triggered syncs) — cfg.BackgroundCtx, or context.Background()
	// when unset. It is not the request context of any HTTP call.
	bgCtx context.Context

	// navDestinations are the web navigation destinations the registered
	// routes wrap, collected by navWrap and pre-initialised by
	// initNavMetrics once registration is complete.
	navDestinations []string

	// watcherMetrics counts doc-lifecycle rule outcomes (docwatch.go). Nil
	// in every server that starts no subscriber; *watcher.Metrics is
	// nil-safe, so the handler is still callable directly in tests.
	watcherMetrics *watcher.Metrics

	// reconcilerMetrics counts spec-reconciler outcomes (gate.go). Nil in
	// every server that starts no subscriber; *reconcilerMetrics is
	// nil-safe, so the handler is still callable directly in tests.
	reconcilerMetrics *reconcilerMetrics

	// branchRulesKick pokes the branch-rules refresh loop (branchrules.go)
	// from the repository_ruleset webhook. Buffered to one, so a kick that
	// arrives mid-refresh is remembered and a burst collapses into one extra
	// pass. Nil in a server that starts no loop; the send has a default, so
	// a kick then drops instead of blocking the delivery.
	branchRulesKick chan struct{}

	// cliCodes holds pending one-time codes for the server-mediated CLI login.
	cliCodes *cliCodeStore

	// consents holds MCP logins awaiting the user's Allow or Deny.
	consents *consentStore

	// mcpCodes holds MCP authorization codes until /oauth/token redeems them.
	mcpCodes *ttlStore[mcpCode]

	// blobs is the object-storage backend for WL-SPEC-78's content-addressed
	// blobs, or nil when no bucket is configured — the blob endpoints then
	// answer 501 and nothing else changes.
	blobs blobstore.Store

	// mdcache memoises rendered task- and document-body HTML on the body's
	// content hash, so a hostile body costs one render per edit rather than
	// one per view (WL-222). Nil in every test that builds a *server directly;
	// *mdrender.Cache is nil-safe and renders each call when nil.
	mdcache *mdrender.Cache

	requests  *prometheus.CounterVec
	durations *prometheus.HistogramVec

	// githubCalls counts the GitHub API calls worklode makes itself — on its
	// own schedule (branchrules.go, mergestatus.go), for a Progress page act
	// (progressmerge.go) or for a change review (reviewchange.go) — by op; see metrics.go's observeGitHubCall.
	githubCalls *prometheus.CounterVec
	// mergeStatusPosts counts merge statuses posted to GitHub (mergestatus.go).
	mergeStatusPosts *prometheus.CounterVec

	syncRuns     *prometheus.CounterVec
	syncDuration prometheus.Histogram
	syncItems    *prometheus.CounterVec

	// assignments counts task assignment actions (assign, unassign, start,
	// stop); see assign.go.
	assignments *prometheus.CounterVec

	// cockpitProjections counts attempted project cockpit projection
	// assemblies, by surface (api, web) and outcome; see cockpit.go.
	cockpitProjections *prometheus.CounterVec

	// cockpitRootCauseCalls records how many rootCauses invocations one
	// project cockpit assembly took (cockpit_rank.go, WL-840) — a direct
	// cost signal for det-v1's blocker-graph walk. A rising or bimodal
	// distribution flags a project whose blocker graph is getting
	// expensive to rank, the metric that would have shown edge-agent's
	// hang building before nginx's own timeout did. No project/task id
	// label: unbounded cardinality, and the point is a fleet-wide
	// distribution, not a per-project breakdown.
	cockpitRootCauseCalls prometheus.Histogram

	// navigations counts web UI page requests, by destination and outcome;
	// see web.go's navWrap and metrics.go's observeNavigation.
	navigations *prometheus.CounterVec

	// homeRenders counts Home page renders, by mode (actor, open, empty);
	// see web.go's homePage and metrics.go's observeHomeRender. navWrap
	// already counts the "home" destination by outcome — this one says which
	// Home the viewer got.
	homeRenders *prometheus.CounterVec

	// spaRequests counts requests the SPA handler answered on the public host
	// (WL-REQ-1304), by outcome; see spaOutcomes.
	spaRequests *prometheus.CounterVec

	// inboxRenders counts cross-project inbox page renders (GET /inbox,
	// WL-REQ-347), by outcome (empty, rendered); see inbox.go's inboxPage and
	// metrics.go's observeInboxRender. navWrap already counts the "inbox"
	// destination by outcome — this one says whether the viewer had anything
	// waiting on them.
	inboxRenders *prometheus.CounterVec

	// formSubmissions counts the web UI's form POSTs, by form (deliverable,
	// task_restore, ...) and outcome; see webform.go and
	// observeFormSubmission.
	// These are the cockpit's form writes; the Progress page's script writes
	// are counted by progressWrites.
	formSubmissions *prometheus.CounterVec
	// progressWrites counts the Progress page's script writes (WL-REQ-1338), by
	// route and outcome; see webform.go and observeProgressWrite.
	progressWrites *prometheus.CounterVec
	// progressFragmentRenders counts the Progress page's row/summary fragment
	// requests (GET .../progress/spec/{doc}, GET .../progress/summary,
	// WL-REQ-1787), by fragment (spec, summary) and outcome; see progress.go and
	// observeProgressFragmentRender.
	progressFragmentRenders *prometheus.CounterVec
	// taskTokens counts task-scoped token mints (WL-306); see metrics.go.
	taskTokens *prometheus.CounterVec

	// crewChanges counts Crew membership changes, by surface (api),
	// action (crewChangeActions), and outcome; see crew.go and observeCrewChange. Labels
	// are bounded on purpose: a project id, an actor id or a role label
	// would each be unbounded cardinality, and none of the three belongs in
	// a metric.
	crewChanges *prometheus.CounterVec

	// stageTransitions and projectCloses count the project lead's two acts,
	// by outcome; see stage.go.
	stageTransitions *outcomeCounter
	projectCloses    *outcomeCounter

	// milestoneChanges counts milestone changes, by action (create, delete,
	// delete_cascade, task_attach, deliverable_attach) and outcome; see milestones.go and
	// observeMilestoneChange. The project, milestone and actor ids are
	// deliberately not labels: all three are unbounded.
	milestoneChanges *prometheus.CounterVec

	// referenceWrites counts entity_edges writes (WL-REQ-122), by rel (see
	// referenceRels) and outcome (ok, error); see references.go and
	// observeReferenceWrite. The from/to ids are deliberately not labels:
	// both are unbounded.
	referenceWrites *prometheus.CounterVec

	// repoMappings counts project/repo mapping changes, by action (add, edit,
	// remove) and outcome; see admin.go and observeRepoMapping. The repo and
	// the project are deliberately not labels: both are unbounded.
	repoMappings *prometheus.CounterVec

	// authzDecisions counts policy decisions by permission and outcome; see
	// authz.go and observeAuthz.
	authzDecisions *prometheus.CounterVec
	// apiSessionRequests counts /api/v1 requests through apiGuard, by outcome
	// (allowed, unauthenticated, forbidden, session_required); see authz.go's
	// apiGuard and observeAPISessionRequest (WL-REQ-1307).
	apiSessionRequests *prometheus.CounterVec

	// refsDerived counts nodes `lode <kind> derive` processed, by kind and
	// outcome, and refsNormalized the ones it rewrote (WL-REQ-1861). Dry runs
	// and diffs write nothing and count nothing.
	refsDerived    *prometheus.CounterVec
	refsNormalized *prometheus.CounterVec
	// refRenames counts `lode <kind> rename` requests (WL-REQ-1945), by
	// kind and outcome; a dry run is not counted.
	refRenames *prometheus.CounterVec

	// approvalDecisions counts decisions submitted to the web and API decide
	// routes, by decision and outcome; see observeApprovalDecision. The session refusal in front of the route is
	// not counted here — worklode_authz_decisions_total already carries it.
	approvalDecisions *prometheus.CounterVec

	// approvalActs counts the acts on an approval that are not decisions —
	// today the impact note — by act and outcome; see observeApprovalAct.
	approvalActs *prometheus.CounterVec

	// approvalRequirements counts approval rows materialized from a review
	// flow, by origin; see observeApprovalRequirements.
	approvalRequirements *prometheus.CounterVec
	// approvalFlowApplies counts applies of an approval flow to a project,
	// by outcome; see observeApprovalFlowApply.
	approvalFlowApplies *prometheus.CounterVec

	// doc sync (WL-RULE-179): runs by result, request duration, docs synced
	// by kind/outcome, and forced (--force) syncs accepted.

	// localMerges counts tasks named in a local merge report, by result
	// (advanced, duplicate, unknown_task); see merges.go. In a repo where
	// both a webhook and a developer's clone report merges, plenty of
	// "duplicate" is the healthy signal — its disappearance means one of the
	// two reporters has stopped.
	localMerges *prometheus.CounterVec

	// eventSubscriberSeeks counts admin seeks of a subscriber's offsets, by
	// subscriber; see events.go and observeEventSubscriberSeek.
	eventSubscriberSeeks *prometheus.CounterVec

	// eventStreamsActive is the number of open follows on the fan-out and
	// eventStreamEventsSent the events pushed over them, eventStreamClosed
	// how they ended and eventStreamRejected the requests refused over the
	// per-actor limit; see eventstream.go. All carry the bounded stream label
	// (eventStreams) and nothing finer: the only cardinality worth adding
	// (the client) is exactly the unbounded one.
	eventStreamsActive    *prometheus.GaugeVec
	eventStreamEventsSent *prometheus.CounterVec
	eventStreamClosed     *prometheus.CounterVec
	eventStreamRejected   *prometheus.CounterVec

	// fan is the event log reader the streams share (WL-REQ-1919).
	fan eventFanout

	// progressStreamsActive is the number of open Progress page follows
	// (GET /projects/{id}/progress/events, WL-REQ-1339) and progressStreamFramesSent
	// the frames pushed over them; see progress.go. A per-project label is
	// deliberately not added: unlike the log follow, one of these opens
	// per Progress page view, so a project label here would be the page's own
	// unbounded traffic all over again.
	progressStreamsActive    prometheus.Gauge
	progressStreamFramesSent prometheus.Counter

	// eventStreamEventsWithheld counts the events event log visibility
	// (WL-RULE-1918) kept from a stream's subject, by stream ("log" or
	// "progress").
	eventStreamEventsWithheld *prometheus.CounterVec

	// activityStreamsActive and activityStreamFramesSent are the same pair
	// for the task page's Activity follow (GET /tasks/{id}/activity/events,
	// WL-REQ-1237).
	activityStreamsActive    prometheus.Gauge
	activityStreamFramesSent prometheus.Counter

	// listExpansions counts list endpoint requests that asked for an
	// expansion, by endpoint (tasks, docs) and expansion (detail, body); see
	// observeListExpansion.
	listExpansions *prometheus.CounterVec

	// blobUploads and blobServes count the two WL-SPEC-78 blob endpoints by
	// outcome; see blobs.go and observeBlobUpload/observeBlobServe. The
	// generic http_requests_total cannot stand in: a dedup and a fresh store
	// are both 200, and a "too large" and a rejected body are both 4xx, yet
	// each pair says something different about whether the bucket is filling
	// up or clients are misbehaving.
	blobUploads *prometheus.CounterVec
	blobServes  *prometheus.CounterVec

	// posterExtractions counts the ffmpeg run every uploaded video gets, by
	// outcome; see storePoster and observePosterExtraction. It is the only
	// signal that this deployment's image actually carries ffmpeg: a poster
	// that cannot be extracted is not an upload failure, so blobUploads reads
	// "stored" either way and nothing else would notice.
	posterExtractions *prometheus.CounterVec

	// blobGCRuns counts POST /api/v1/blobs/gc invocations by mode (dry_run,
	// apply) and outcome; blobGCObjects counts what each run found or acted
	// on, by action. See blobgc.go and observeBlobGC.
	blobGCRuns    *prometheus.CounterVec
	blobGCObjects *prometheus.CounterVec

	// taskBlobRefs counts the explicit half of a task's blob reference graph
	// changed by the attach/detach endpoints, by action; see blobs.go and
	// observeTaskBlobRef. The embedded half follows the task body via
	// ReconcileEmbedded and is not counted here — it is not a distinct
	// caller action.
	taskBlobRefs *prometheus.CounterVec

	// deletes counts WL-SPEC-75's tombstone operations by entity, op and
	// outcome; see softdelete.go and observeDelete. http_requests_total cannot
	// stand in for the outcome that matters: a prod instance refusing a
	// justification-less delete and a delete of a row that does not exist are
	// both 4xx, and only the first says a client has not learned the rule.
	deletes *prometheus.CounterVec

	// kindAliasUses counts requests naming a deprecated task kind that was
	// normalised to its current name, by alias and surface; see
	// kindalias.go. A sustained zero across these surfaces is not the whole
	// picture: plan-document bodies (internal/designdoc/plantasks.go) are a
	// stored input normalised the same way but not counted here, since they
	// are discoverable by querying the documents themselves rather than by
	// watching a request-shaped metric (WL-138).
	kindAliasUses *prometheus.CounterVec

	// overviewReads counts WL-SPEC-82's four read endpoints by read and
	// outcome, and deriveRuns counts each server-side deriver a POST
	// /api/v1/derive ran, by source and outcome. See overview.go and
	// observeOverviewRead/observeDeriveRun. http_requests_total cannot stand
	// in for either: a graph-less instance answering 503 and a broken SPARQL
	// endpoint answering 500 are both "not 200", and one POST runs two
	// derivers whose outcomes differ — a skipped no-op and a replaced graph
	// are the same 200.
	overviewReads *prometheus.CounterVec
	deriveRuns    *prometheus.CounterVec

	// morningBriefRenders counts Morning Brief section renders, by outcome
	// (rendered, empty, truncated); see morningbrief.go and
	// metrics.go's observeMorningBriefRender.
	morningBriefRenders *prometheus.CounterVec
	// briefReviews counts review-advance attempts (moving the brief's
	// cursor forward), by outcome (advanced, noop, invalid); see
	// metrics.go's observeBriefReview.
	briefReviews *prometheus.CounterVec

	// probeReports counts POST /api/v1/artifact-reports (WL-RULE-121), by state
	// (hooks.CatalogStates, or "invalid" for one that fails validation) and
	// result (ok, duplicate, unrouted, invalid, error); see probe.go and
	// observeProbeReport.
	probeReports *prometheus.CounterVec

	// deliverableReports counts user-reported deliverable state (WL-RULE-121),
	// by source (cli, web) and outcome (reported, refused, invalid, not_found,
	// error);
	// see deliverables.go and observeDeliverableReport.
	deliverableReports *prometheus.CounterVec
	// deliverableVersions counts versions put up for sign-off, by outcome, and
	// publishGates the answers of the publish gate (WL-REQ-1608); see
	// signoffs.go.
	deliverableVersions *prometheus.CounterVec
	publishGates        *prometheus.CounterVec
	// projectDocumentWrites counts documents register writes (WL-REQ-1798)
	// by op; see projectdocuments.go.
	projectDocumentWrites *prometheus.CounterVec
	// ideaWrites counts successful ideas writes (WL-REQ-1799) by op; see
	// ideas.go.
	ideaWrites *prometheus.CounterVec
	// intakeFlow counts the steps ideas take from intake to a project
	// (WL-REQ-1609); see intake.go.
	intakeFlow *prometheus.CounterVec
	// jumpCompletions counts jump box requests (WL-REQ-1246); see observeJump.
	jumpCompletions *prometheus.CounterVec

	// planBudgetChecks counts createDoc/updateDocBody's plan token budget
	// check (S6, S19), by outcome (ok, warn, refused); see planbudget.go and
	// observePlanBudgetCheck. Only plan bodies are checked, so a spec/ADR
	// write never contributes a data point.
	planBudgetChecks *prometheus.CounterVec
}

// intakeProject returns the project shared ideas go to (WL-REQ-1799), and
// false when LODE_INTAKE_PROJECT is unset.
func (s *server) intakeProject() (id string, ok bool) {
	return s.cfg.IntakeProject, s.cfg.IntakeProject != ""
}

// validatePublicURL ensures PublicURL is an absolute http(s) URL with a host,
// so the derived web callback redirect URIs are well-formed.
func validatePublicURL(publicURL string) error {
	return validateURL("LODE_PUBLIC_URL", publicURL)
}

func validateURL(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s must be an absolute http(s) URL (e.g. https://lode.example.com)", name)
	}
	return nil
}

// requireWebSecrets checks the two settings every browser-facing login
// provider needs, naming the feature in the refusal. Both providers stated
// these checks identically before, which also meant parsing PublicURL twice
// when both were configured.
func (cfg Config) requireWebSecrets(feature string) error {
	if cfg.SessionSecret == "" {
		return fmt.Errorf("LODE_SESSION_SECRET is required when %s is enabled", feature)
	}
	if cfg.PublicURL == "" {
		return fmt.Errorf("LODE_PUBLIC_URL is required when %s is enabled", feature)
	}
	return validatePublicURL(cfg.PublicURL)
}

// registerRoutes builds the public mux: the whole route table in one place,
// separate from NewServer's config validation and background startup.
//
// Every route is registered through a router, which looks its guard up in
// routeGuards (router.go) and panics on a pattern the table does not name.
// The permission a route requires is therefore stated as data, in one
// reviewable place, rather than implied by how its handler is wrapped; see
// authz.go for the policy it is checked against.
func (s *server) registerRoutes(reg prometheus.Registerer) (*http.ServeMux, error) {
	mux := http.NewServeMux()
	r := newRouter(s, mux)

	s.registerCockpit(r)
	s.registerAPI(r, reg)
	s.registerShared(r)
	s.registerSPA(r)

	b, err := servedOpenAPI()
	if err != nil {
		return nil, err
	}
	s.openapiJSON = b

	// The table describes exactly the routes above: an entry nothing
	// registered is dead policy that reads like a guard, so it fails the boot
	// rather than sitting in the file looking enforced.
	if err := r.checkComplete(); err != nil {
		return nil, err
	}
	// The nav zero-series are minted by the caller (NewServer), not here: they
	// are derived from what registration collected, so anything that runs
	// inside this function could be outrun by a route registered below it.
	return mux, nil
}

// registerCockpit registers the templ cockpit — every page, fragment and
// form, plus the static asset handler they load — through r. A path the SPA
// handles is registered by registerSPA instead (WL-REQ-1303).
func (s *server) registerCockpit(r *router) {
	// Read-mostly web UI. These resolve a session cookie to a subject and
	// apply the policy (webGuard); an unauthenticated visitor is sent to
	// /auth/login, and when no login provider is configured the UI stays open
	// as in v1 — as one named decision rather than a silent passthrough (see
	// authOpen, and the open-UI follow-up in docs/follow-ups.md). The five
	// global destinations (WL-REQ-331) and the project-local
	// destinations below each record one
	// worklode_web_navigation_requests_total observation via navWrap; the
	// routes Home, Reviews and Deliveries kept after leaving that list record
	// theirs the same way.
	r.web("GET /{$}", s.navWrap("home", s.homePage))
	r.web("POST /home/reviewed", s.navWrap("brief_review", s.requireSession(permWebWrite, s.reviewedThroughNow)))
	r.web("GET /intake", s.navWrap("intake", s.globalPlaceholder("intake", "Intake",
		"Intake capture and the Discovery-to-Editorial-Evaluation pipeline arrive with WL-REQ-342 and WL-REQ-125.")))
	// The literal-segment patterns win over the {section} wildcard below for
	// the destinations that are built; everything else still lands on the
	// honest placeholder.
	r.web("GET /projects/{id}/milestones", s.navWrap("milestones", s.milestonesPage))
	r.web("POST /projects/{id}/milestones/{mid}/references", s.navWrap("milestones", s.addMilestoneReferenceFromForm))
	r.web("GET /projects/{id}/progress", s.navWrap("progress", s.progressPage))
	r.web("GET /projects/{id}/progress/events", s.progressEvents)
	// Not navWrapped: fragments are fetched by the page script, never
	// navigated to directly, like the events stream above.
	r.web("GET /projects/{id}/progress/spec/{doc}", s.progressRowFragment)
	r.web("GET /projects/{id}/progress/summary", s.progressSummaryFragment)
	// Not navWrapped: the page script fetches it and reads JSON back, so it
	// is never a navigated page (WL-REQ-1338 rule 4), like /preview.
	r.web("POST /projects/{id}/progress/accept", s.progressAccept)
	r.web("POST /projects/{id}/progress/plan", s.progressPlan)
	r.web("POST /projects/{id}/progress/rally/add", s.progressRallyAdd)
	r.web("POST /projects/{id}/progress/rally/confirm", s.progressRallyConfirm)
	r.web("POST /projects/{id}/progress/rally/discard", s.progressRallyDiscard)
	r.web("POST /projects/{id}/progress/merge", s.progressMerge)
	r.web("POST /projects/{id}/tasks/publish", s.publishTasksFromPage)
	r.web("GET /projects/{id}/deliverables", s.navWrap("deliverables", s.deliverablesPage))
	r.web("GET /projects/{id}/deliverables/new", s.navWrap("deliverable_new", s.newDeliverablePage))
	r.web("POST /projects/{id}/deliverables", s.navWrap("deliverable_new", s.createDeliverableFromForm))
	r.web("POST /deliverables/{id}/report", s.navWrap("deliverables", s.reportDeliverableFromForm))
	r.web("GET /projects/{id}/deleted", s.navWrap("deleted", s.deletedPage))
	r.web("POST /projects/{id}/deleted/tasks/restore", s.navWrap("deleted", s.restoreTaskFromForm))
	r.web("POST /projects/{id}/deleted/docs/restore", s.navWrap("deleted", s.restoreDocFromForm))
	// The MarkdownInput component's fragment endpoint (WL-299): not
	// navWrapped — it answers a fragment to the component's fetch, never a
	// navigated page.
	r.web("POST /preview", s.previewMarkdown)
	r.web("GET /projects/{id}/{section}", s.navWrap("project_section", s.projectSectionPage))
	r.web("GET /inbox", s.navWrap("inbox", s.inboxPage))
	r.web("GET /reviews", s.navWrap("reviews", s.reviewsPage))
	r.web("GET /approvals/{id}", s.navWrap("reviews", s.approvalPage))
	r.web("GET /deliveries", s.navWrap("deliveries", s.globalPlaceholder("", "Deliveries",
		"Publication, deployment, and operational delivery evidence arrive with WL-RULE-112 and WL-RULE-121.")))
	// Knowledge is the document corpus: WL-REQ-331 defines the destination
	// as "documents and graph-backed expert views", and /docs is the half of
	// it that exists. /knowledge stays as a redirect so the spec's own
	// spelling of the URL resolves; it renders no page, so it records no
	// navigation.
	r.web("GET /knowledge", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/docs", http.StatusFound)
	})
	// /tasks/{id}, /docs/{id} and /docs/versions/{id}/{n} redirect to the S20
	// canonical URL below and serve a page only for an entity that has none,
	// so they are not navWrapped.
	r.web("GET /tasks/{id}", s.taskPage)
	r.web("GET /tasks/{id}/activity/events", s.taskActivityEvents)
	// The document corpus (WL-REQ-164) is read-only in the cockpit: writing
	// a document is an authoring act performed through the API and the CLI,
	// where the body — the artifact itself — comes from a file.
	r.web("GET /docs", s.navWrap("knowledge", s.docsPage))
	r.web("GET /docs/{id}", s.docPage)
	// /docs/versions/{id}/{n}, not /docs/{id}/versions/{n}: see routeGuards'
	// comment on this route in router.go.
	r.web("GET /docs/versions/{id}/{n}", s.docVersionPage)
	// The reference redirect (WL-301): not navWrapped — it answers a 302,
	// never a page.
	r.web("GET /docs/ref/{ref...}", s.docRefRedirect)
	// The S20 canonical URL scheme: the rule page and its version sibling,
	// the task and document pages under /projects/{proj}/{kind}/{n}, and the
	// resolving redirect the autolinker targets. projectEntityPage records
	// the navigation metric for documents itself, since tasks share its
	// route. ruleRefRedirect only ever 302s, like docRefRedirect above.
	r.web("GET /projects/{proj}/rule/{n}", s.navWrap("knowledge", s.rulePage))
	r.web("GET /projects/{proj}/rule/{n}/{ver}", s.navWrap("knowledge", s.rulePage))
	r.web("POST /projects/{id}/rule/{n}/accept", s.acceptRuleFromPage)
	r.web("GET /projects/{proj}/term/{slug}", s.navWrap("knowledge", s.termPage))
	r.web("GET /projects/{proj}/{kind}/{n}", s.projectEntityPage)
	r.web("GET /projects/{proj}/{kind}/{n}/{ver}", s.projectEntityPage)
	r.web("GET /rules/{ref}", s.ruleRefRedirect)
	r.web("GET /{ref}", s.refShortcut)
	// The drift board (WL-SPEC-82) is the graph-backed half of Knowledge, so it
	// marks that destination current rather than taking an eighth nav entry
	// (see primaryNav's doc comment). Read-only: it renders no act.
	r.web("GET /drift", s.navWrap("drift", s.driftPage))
	// The cockpit's decide form is session-only: an open instance has no
	// identity to attribute a decision to. Token subjects decide through
	// POST /api/v1/approvals/{id}/decide, which checks group freshness
	// (WL-REQ-1608).
	r.web("POST /approvals/{id}/decide", s.navWrap("approval_decide", s.requireSession(permApprovalDecide, s.decideApproval)))
	// The dependent owner's note on an open impact review (WL-REQ-124), the
	// other half of that lifecycle: written before a prior approver decides,
	// and a web-session act like the cockpit's decide form.
	r.web("POST /approvals/{id}/note", s.navWrap("approval_note", s.requireSession(permApprovalNote, s.noteApproval)))
	r.public("GET /assets/", s.assetHandler())
}

// registerAPI registers the JSON API, its webhooks, and the CLI/OIDC auth
// endpoints through r. On a two-host server (WL-REQ-1303) r is the public
// host's router; on a single-host server it is the one router every route
// shares.
func (s *server) registerAPI(r *router, reg prometheus.Registerer) {
	// Webhooks authenticate with HMAC signatures, not bearer tokens. The
	// handler itself rejects all requests with 503 when its secret is empty.
	// onSkillPush triggers an async sync on a push matching a configured
	// skill source; skillSources is nil when none are configured, so
	// MatchesPush always reports false and the closure is a no-op.
	onSkillPush := func(repo, branch string) bool {
		if !skillsync.MatchesPush(s.skillSources, repo, branch) {
			return false
		}
		go s.runSkillSync(s.bgCtx, "webhook push")
		return true
	}
	hookMetrics := hooks.NewMetrics(reg)
	s.hookMetrics = hookMetrics
	s.pollMetrics = reconcile.NewMetrics(reg)
	s.reviewMetrics = review.NewMetrics(reg)
	r.public("POST /hooks/github", hooks.NewGitHubHandler(s.st, s.cfg.GitHubWebhookSecret, s.log, onSkillPush, s.appAuth, s.kickBranchRules, hookMetrics))
	r.public("POST /hooks/flux", hooks.NewFluxHandler(s.st, s.cfg.FluxWebhookSecret, s.cfg.ClusterEnvMap, s.log, hookMetrics))
	r.public("POST /hooks/catalog", hooks.NewCatalogHandler(s.st, s.cfg.CatalogWebhookSecret, s.log, hookMetrics))
	r.public("POST /hooks/ci", hooks.NewCIHandler(s.st, s.cfg.CIWebhookSecret, s.log, hookMetrics))
	r.public("POST /hooks/pipeline", hooks.NewPipelineHandler(s.st, s.cfg.PipelineWebhookSecret, s.log, hookMetrics))
	r.public("POST /hooks/cms", hooks.NewCMSHandler(s.st, s.cfg.CMSWebhookSecret, s.log, hookMetrics))

	// SSO token exchange + config discovery for the CLI login flow. Registered
	// outside the /api/v1 bearer-auth middleware, like /healthz and /hooks/*.
	// Both 404 when OIDC is unconfigured (s.oidc == nil).
	r.publicFunc("GET /auth/oidc/config", s.oidcConfig)
	r.publicFunc("POST /auth/oidc/token", s.oidcTokenExchange)

	// The MCP server (WL-REQ-1822). Its tools call this mux in-process with
	// the caller's own token (WL-RULE-1823).
	s.mcpMetrics = mcp.NewMetrics(reg)
	mcpHandler := mcp.New(mcp.Config{
		API: r.mux, PublicURL: s.cfg.PublicURL, SessionSecret: s.cfg.SessionSecret, Now: s.st.Now,
		Metrics: s.mcpMetrics, Lode: s.cfg.MCPLode,
	})
	r.bearerAPI("POST /mcp", mcpHandler.ServeHTTP)
	r.bearerAPI("GET /mcp", mcpHandler.ServeHTTP)
	r.publicFunc("GET /.well-known/oauth-protected-resource", s.protectedResourceMetadata)
	r.publicFunc("GET /.well-known/oauth-protected-resource/mcp", s.protectedResourceMetadata)
	r.publicFunc("GET /.well-known/oauth-authorization-server", s.authorizationServerMetadata)
	r.publicFunc("GET /oauth/authorize", s.oauthAuthorize)
	r.publicFunc("POST /oauth/consent", s.oauthConsent)
	r.publicFunc("POST /oauth/token", s.oauthToken)

	// Provider-neutral, server-mediated CLI login (see cliauth.go).
	r.publicFunc("GET /.well-known/lode-login", s.wellKnownLogin)
	r.publicFunc("GET /auth/cli/login", s.cliLogin)
	r.publicFunc("POST /auth/cli/token", s.cliToken)
	// Agent telemetry ingest (WL-REQ-1234). Not under /api/v1: the path is
	// the OTLP convention, so a stock exporter reaches it with
	// OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=<server>/otlp/v1/logs. Bearer auth
	// like the rest of the agent surface.
	s.otlpMetrics = otlp.NewMetrics(reg)
	s.otlpLimit = otlp.NewLimiter()
	if up := strings.TrimSuffix(s.cfg.OTLPUpstream, "/"); up != "" {
		s.otlpForward = otlp.NewForwarder(up, s.cfg.OTLPUpstreamToken, s.otlpMetrics)
	}
	r.api("POST /otlp/v1/logs", s.ingestOTLPLogs)

	r.api("POST /api/v1/tasks", s.createTask)
	r.api("GET /api/v1/tasks", s.listTasks)
	r.api("GET /api/v1/tasks/{id}", s.getTask)
	r.api("GET /api/v1/tasks/{id}/brief", s.taskBrief)
	r.api("GET /api/v1/blockers", s.getBlockers)
	r.api("GET /api/v1/tasks/{id}/blockers", s.getTaskBlockers)
	r.api("GET /api/v1/tasks/{id}/cost", s.getTaskCost)
	r.api("PATCH /api/v1/tasks/{id}", s.patchTask)
	r.api("PUT /api/v1/tasks/{id}/skills", s.setTaskSkills)
	r.api("POST /api/v1/tasks/{id}/reviewers", s.setTaskReviewers)
	r.api("GET /api/v1/tasks/{id}/checklist", s.getChecklist)
	r.api("POST /api/v1/tasks/{id}/checklist", s.setChecklistItem)
	r.api("POST /api/v1/tasks/{id}/edges", s.addEdge)
	r.api("DELETE /api/v1/tasks/{id}/edges", s.removeEdge)
	r.api("POST /api/v1/tasks/{id}/governed-by", s.govern)
	r.api("DELETE /api/v1/tasks/{id}/governed-by", s.ungovern)
	r.api("POST /api/v1/tasks/{id}/decompose", s.decomposeTask)
	r.api("POST /api/v1/tasks/claim-next", s.claimNext)
	r.api("POST /api/v1/work/replan", s.replan)
	r.api("POST /api/v1/tasks/{id}/claim", s.claimTask)
	r.api("POST /api/v1/tasks/{id}/renew", s.renewLease)
	r.api("POST /api/v1/tasks/{id}/release", s.releaseLease)
	r.api("POST /api/v1/tasks/{id}/assign", s.assignTask)
	r.api("POST /api/v1/tasks/{id}/unassign", s.unassignTask)
	r.api("POST /api/v1/tasks/{id}/start", s.startTask)
	r.api("POST /api/v1/tasks/{id}/stop", s.stopTask)
	r.api("POST /api/v1/tasks/{id}/lease/worktree", s.rebindWorktree)
	r.api("POST /api/v1/tasks/{id}/agent-session", s.touchAgentSession)
	r.api("POST /api/v1/tasks/{id}/agent-session/end", s.endAgentSession)
	r.api("POST /api/v1/tasks/{id}/instructions", s.enqueueInstruction)
	r.api("GET /api/v1/tasks/{id}/decisions", s.listDecisions)
	r.api("GET /api/v1/tasks/{id}/decisions/{key}", s.getDecision)
	r.api("POST /api/v1/tasks/{id}/decisions", s.poseDecision)
	r.api("PATCH /api/v1/tasks/{id}/decisions/{key}", s.editDecision)
	r.api("POST /api/v1/tasks/{id}/decisions/{key}/decide", s.decideDecision)
	r.api("POST /api/v1/instructions/claim", s.claimInstructions)
	r.api("POST /api/v1/tasks/{id}/state", s.setTaskState)
	r.api("POST /api/v1/tasks/{id}/abandon", s.abandonTask)
	r.api("POST /api/v1/tasks/{id}/complete", s.completeTask)
	r.api("POST /api/v1/tasks/{id}/escalate", s.escalateTask)
	r.api("POST /api/v1/tasks/{id}/gap", s.reportGap)
	r.api("POST /api/v1/tasks/{id}/fix", s.reportFix)
	r.api("POST /api/v1/tasks/{id}/reopen", s.reopenTask)
	r.api("GET /api/v1/tasks/{id}/timeline", s.taskTimeline)
	r.api("DELETE /api/v1/tasks/{id}", s.deleteTask)
	r.api("POST /api/v1/tasks/{id}/undelete", s.undeleteTask)
	r.api("GET /api/v1/tasks/{id}/blobs", s.listTaskBlobs)
	r.api("POST /api/v1/tasks/{id}/blobs", s.attachTaskBlob)
	r.api("DELETE /api/v1/tasks/{id}/blobs/{hash}", s.detachTaskBlob)

	r.api("POST /api/v1/docs", s.createDoc)
	r.api("GET /api/v1/docs", s.listDocs)
	r.api("GET /api/v1/docs/resolve", s.resolveDocRef)
	r.api("GET /api/v1/docs/lint", s.lintDocs)
	r.api("POST /api/v1/docs/covers/resolve", s.resolveExternalCovers)
	r.api("GET /api/v1/docs/sections", s.listCorpusSections)
	r.api("GET /api/v1/docs/{id}", s.getDoc)
	r.api("GET /api/v1/docs/{id}/progress", s.getSpecProgress)
	r.api("GET /api/v1/docs/{id}/versions", s.listDocVersions)
	r.api("GET /api/v1/docs/{id}/referrers", s.listDocReferrers)
	r.api("GET /api/v1/docs/{id}/versions/{n}", s.getDocVersion)
	r.api("GET /api/v1/rules", s.listRules)
	r.api("POST /api/v1/rules", s.addRule)
	r.api("GET /api/v1/rules/{id}", s.getRule)
	r.api("POST /api/v1/rules/{id}/accept", s.acceptRule)
	r.api("PUT /api/v1/rules/{id}", s.editRule)
	r.api("PATCH /api/v1/rules/{id}", s.patchRule)
	r.api("GET /api/v1/rules/{id}/closure", s.getRuleClosure)
	r.api("GET /api/v1/rules/{id}/referrers", s.listRuleReferrers)
	r.api("GET /api/v1/projects/{id}/rules/lint", s.getRuleLint)
	r.api("GET /api/v1/rules/{id}/versions", s.listRuleVersions)
	r.api("GET /api/v1/rules/{id}/versions/{n}", s.getRuleVersion)
	r.api("POST /api/v1/rules/{id}/edges", s.linkRule)
	r.api("DELETE /api/v1/rules/{id}/edges", s.unlinkRule)
	r.api("GET /api/v1/locks/{kind}/{id}", s.getLock)
	r.api("POST /api/v1/locks/{kind}/{id}", s.takeLock)
	r.api("PUT /api/v1/locks/{kind}/{id}", s.checkInLock)
	r.api("DELETE /api/v1/locks/{kind}/{id}", s.releaseLock)
	r.api("POST /api/v1/locks/{kind}/{id}/unlock", s.unlockBody)
	r.api("POST /api/v1/projects/{id}/rules/supersede", s.supersedeRules)
	r.api("POST /api/v1/projects/{id}/refs/derive", s.deriveRefs)
	r.api("POST /api/v1/refs/rename", s.renameRef)
	r.api("GET /api/v1/projects/{id}/refs/stats", s.refStats)
	r.api("GET /api/v1/projects/{id}/terms", s.listTerms)
	r.api("PUT /api/v1/docs/{id}/body", s.updateDocBody)
	r.api("POST /api/v1/docs/{id}/patch", s.patchDoc)
	r.api("PUT /api/v1/docs/{id}/edges", s.replaceDocEdges)
	r.api("POST /api/v1/docs/{id}/edges", s.linkDocEdge)
	r.api("DELETE /api/v1/docs/{id}/edges", s.unlinkDocEdge)
	r.api("POST /api/v1/docs/{id}/rules", s.arrangeRule)
	r.api("DELETE /api/v1/docs/{id}/rules/{rule}", s.unarrangeRule)
	r.api("PATCH /api/v1/docs/{id}", s.setDocColumns)
	r.api("POST /api/v1/docs/{id}/submit", s.submitDoc)
	r.api("POST /api/v1/docs/{id}/accept", s.acceptDoc)
	r.api("POST /api/v1/docs/{id}/revise", s.reviseDoc)
	r.api("POST /api/v1/docs/{id}/withdraw", s.withdrawDoc)
	r.api("POST /api/v1/docs/{id}/owner", s.transferDocOwner)
	r.api("POST /api/v1/docs/{id}/notes", s.addDocNote)
	r.api("GET /api/v1/docs/{id}/threads", s.docThreads)
	r.api("POST /api/v1/docs/{id}/threads", s.openDocThread)
	r.api("GET /api/v1/rules/{id}/threads", s.ruleThreads)
	r.api("POST /api/v1/reviews", s.openReview)
	r.api("GET /api/v1/reviews", s.listReviews)
	r.api("GET /api/v1/reviews/{id}", s.getReview)
	r.api("POST /api/v1/reviews/{id}/threads", s.openReviewThread)
	r.api("POST /api/v1/reviews/{id}/threads/{tid}/messages", s.replyThread)
	r.api("POST /api/v1/reviews/{id}/threads/{tid}/resolve", s.resolveThread)
	r.api("POST /api/v1/threads/{tid}/messages", s.replyThread)
	r.api("POST /api/v1/threads/{tid}/resolve", s.resolveThread)
	r.api("POST /api/v1/reviews/{id}/rounds", s.submitRound)
	r.api("GET /api/v1/reviews/{id}/rounds/{n}", s.getRound)
	r.api("GET /api/v1/reviews/{id}/events", s.reviewEvents)
	r.api("PUT /api/v1/reviews/{id}/guide", s.putReviewGuide)
	r.api("GET /api/v1/reviews/{id}/guide", s.getReviewGuide)
	r.api("GET /api/v1/reviews/{id}/diff", s.getReviewDiff)
	r.api("GET /api/v1/reviews/{id}/blob", s.getReviewBlob)
	r.api("GET /api/v1/docs/{id}/notes", s.listDocNotes)
	r.api("POST /api/v1/docs/{id}/reviewers", s.setDocReviewers)
	r.api("POST /api/v1/docs/{id}/request-approval", s.requestDocApproval)
	r.api("PUT /api/v1/docs/{id}/revision", s.updateDocRevision)
	r.api("DELETE /api/v1/docs/{id}/revision", s.discardDocRevision)
	r.api("POST /api/v1/docs/{id}/revision/accept", s.acceptDocRevision)
	r.api("DELETE /api/v1/docs/{id}", s.deleteDoc)
	r.api("POST /api/v1/docs/{id}/undelete", s.undeleteDoc)

	r.api("GET /api/v1/approvals", s.listApprovals)
	r.api("POST /api/v1/approvals", s.requireApproval)
	r.api("POST /api/v1/approvals/{id}/decide", s.decideApprovalAPI)

	r.api("GET /api/v1/skills", s.listSkills)
	r.api("GET /api/v1/skills/{name}", s.getSkill)
	r.api("GET /api/v1/skills/{name}/archive/{hash}", s.skillArchive)
	r.api("POST /api/v1/skills/recommend", s.recommendSkills)
	r.api("POST /api/v1/skills/sync", s.syncSkills)

	r.api("GET /api/v1/search", s.search)
	r.api("GET /api/v1/jump", s.jump)

	r.api("GET /api/v1/probe-targets", s.probeTargets)
	r.api("POST /api/v1/artifact-reports", s.createArtifactReport)

	r.api("POST /api/v1/blobs", s.uploadBlob)
	r.api("POST /api/v1/blobs/gc", s.blobGC)

	r.api("GET /api/v1/secrets/catalog", s.secretsCatalog)
	r.api("POST /api/v1/tasks/{id}/secrets-materialized", s.secretsMaterialized)
	r.api("POST /api/v1/merges", s.reportMerge)

	// Project, actor, and token management is admin-only (permProjectAdmin /
	// permActorAdmin in routeGuards): any bearer token may otherwise mint
	// further tokens, which is privilege escalation.
	r.api("POST /api/v1/projects", s.createProject)
	r.api("GET /api/v1/projects", s.listProjects)
	// Literal segment, so Go's mux prefers it over the wildcard route below.
	r.api("GET /api/v1/projects/resolve", s.resolveProjectByRemote)
	r.api("GET /api/v1/repos/branch-rules", s.getBranchRules)
	r.api("GET /api/v1/projects/{id}", s.getProject)
	r.api("GET /api/v1/projects/{id}/cockpit", s.projectCockpit)
	r.api("GET /api/v1/projects/{id}/rally", s.getProjectRally)
	r.api("GET /api/v1/projects/{id}/progress", s.getProjectProgress)
	r.api("GET /api/v1/projects/{id}/graph", s.getProjectGraph)
	r.api("GET /api/v1/projects/{id}/deliverables", s.listProjectDeliverables)
	r.api("POST /api/v1/projects/{id}/deliverables", s.createDeliverable)
	r.api("PATCH /api/v1/deliverables/{id}", s.patchDeliverable)
	r.api("POST /api/v1/deliverables/{id}/report", s.reportDeliverable)
	r.api("GET /api/v1/deliverables/{id}", s.getDeliverable)
	r.api("GET /api/v1/projects/{id}/milestones", s.listProjectMilestones)
	r.api("POST /api/v1/projects/{id}/milestones", s.createMilestone)
	r.api("GET /api/v1/milestones/{id}", s.getMilestone)
	r.api("DELETE /api/v1/milestones/{id}", s.deleteMilestone)
	r.api("POST /api/v1/references", s.createReference)
	r.api("GET /api/v1/references", s.listReferences)
	r.api("GET /api/v1/crew", s.listCrew)
	r.api("GET /api/v1/projects/{id}/participants", s.listCrewMembers)
	r.api("GET /api/v1/projects/{id}/summary", s.getProjectSummary)
	r.api("GET /api/v1/projects/{id}/documents", s.listProjectDocuments)
	r.api("POST /api/v1/projects/{id}/documents", s.createProjectDocument)
	r.api("PATCH /api/v1/documents/{id}", s.patchProjectDocument)
	r.api("DELETE /api/v1/documents/{id}", s.deleteProjectDocument)
	r.api("GET /api/v1/ideas", s.listIdeas)
	r.api("POST /api/v1/ideas", s.createIdea)
	r.api("GET /api/v1/ideas/{id}", s.getIdea)
	r.api("PATCH /api/v1/ideas/{id}", s.patchIdea)
	r.api("POST /api/v1/ideas/{id}/share", s.shareIdea)
	r.api("DELETE /api/v1/ideas/{id}", s.deleteIdea)
	r.api("GET /api/v1/ideas/{id}/litmus-tests", s.listLitmusTests)
	r.api("POST /api/v1/ideas/{id}/litmus-tests", s.addLitmusTest)
	r.api("GET /api/v1/ideas/{id}/pre-research", s.getPreResearch)
	r.api("PUT /api/v1/ideas/{id}/pre-research", s.putPreResearch)
	r.api("GET /api/v1/ideas/{id}/sources", s.listIdeaSources)
	r.api("POST /api/v1/ideas/{id}/sources", s.createIdeaSource)
	r.api("GET /api/v1/intake", s.listIntake)
	r.api("GET /api/v1/intake/{id}", s.getIntake)
	r.api("POST /api/v1/intake/{id}/selection", s.startSelection)
	r.api("POST /api/v1/intake/{id}/gate1", s.recordGate1)
	r.api("POST /api/v1/intake/{id}/gate2", s.recordGate2)
	r.api("PUT /api/v1/intake/{id}/proposal", s.putLaunchProposal)
	r.api("POST /api/v1/intake/{id}/close", s.closeIntake)
	r.api("GET /api/v1/deliverables/{id}/versions", s.listDeliverableVersions)
	r.api("POST /api/v1/deliverables/{id}/versions", s.submitDeliverableVersion)
	r.api("GET /api/v1/deliverables/{id}/publish-gate", s.getPublishGate)
	r.api("POST /api/v1/approvals/{id}/note", s.noteApprovalAPI)
	r.api("GET /api/v1/projects/{id}/stage", s.getProjectStage)
	r.api("POST /api/v1/projects/{id}/stage", s.enterStage)
	r.api("POST /api/v1/projects/{id}/close", s.closeProject)
	r.api("POST /api/v1/projects/{id}/participants", s.addCrewMember)
	r.api("DELETE /api/v1/projects/{id}/participants/{actor}", s.removeCrewMember)
	r.api("POST /api/v1/projects/{id}/lead-handoff", s.requestLeadHandoff)
	r.api("DELETE /api/v1/projects/{id}/lead-handoff", s.cancelLeadHandoff)
	r.api("POST /api/v1/projects/{id}/lead-handoff/accept", s.acceptLeadHandoff)
	r.api("POST /api/v1/projects/{id}/lead-handoff/authorize", s.authorizeLeadHandoff)
	r.api("POST /api/v1/projects/{id}/invitations", s.inviteToCrew)
	r.api("POST /api/v1/projects/{id}/invitations/{inv}/link", s.linkCrewInvitation)
	r.api("DELETE /api/v1/projects/{id}/invitations/{inv}", s.withdrawCrewInvitation)
	r.api("GET /api/v1/projects/{id}/contributors", s.listContributors)
	r.api("GET /api/v1/projects/{id}/crew-history", s.listCrewHistory)
	r.api("PATCH /api/v1/projects/{id}", s.patchProject)
	r.api("PATCH /api/v1/projects/{id}/settings", s.patchProjectSettings)
	r.api("POST /api/v1/projects/{id}/session-usage", s.reportProjectSessionUsage)
	r.api("POST /api/v1/projects/{id}/repos", s.addRepo)
	r.api("POST /api/v1/projects/{id}/approval-flow", s.applyApprovalFlow)
	r.api("PATCH /api/v1/repos/{owner}/{name}", s.patchRepo)
	r.api("DELETE /api/v1/repos/{owner}/{name}", s.removeRepo)

	r.api("POST /api/v1/actors", s.createActor)
	r.api("POST /api/v1/tasks/{id}/tokens", s.mintTaskToken)
	r.api("POST /api/v1/actors/{id}/tokens", s.createToken)
	r.api("DELETE /api/v1/tokens", s.revokeToken)

	r.api("GET /api/v1/events", s.listEvents)
	r.api("GET /api/v1/events/stream", s.streamEvents)
	r.api("GET /api/v1/event-subscribers", s.listEventSubscribers)
	r.api("GET /api/v1/graph/projection/failures", s.listProjectionFailures)
	r.api("POST /api/v1/event-subscribers/{name}/seek", s.seekEventSubscriber)

	r.api("GET /api/v1/whoami", s.whoami)
	r.api("POST /api/v1/reconcile", s.reconcile)

	// WL-SPEC-82's read surface (overview.go). The critical path answers
	// from the backbone alone; drift and gaps need a graph and
	// 503 without one. The derive POST is admin-only — it replaces org-wide
	// named graphs.
	r.api("GET /api/v1/drift", s.getDrift)
	r.api("GET /api/v1/gaps", s.getGaps)
	r.api("GET /api/v1/critical-path", s.getCriticalPath)
	r.api("POST /api/v1/derive", s.postDerive)

	r.publicFunc("GET /api/v1/openapi.json", s.serveOpenAPI)
}

// registerShared registers the routes both the cockpit and the API reach:
// the login/callback redirects, and the blob asset route an <img> on a
// cockpit page and an agent's bearer-token fetch both load.
func (s *server) registerShared(r *router) {
	// The blob asset route (WL-REQ-229). Neither an API route nor a web
	// page: a browser <img> on a task page fetches it with a session cookie
	// and an agent fetches it with a bearer token, so it takes either — see
	// eitherGuard in authz.go and r.asset in router.go.
	r.asset("GET /blob/{hash}", s.serveBlob)
	r.publicFunc("GET /auth/login", s.navWrap("auth", s.authLogin))
	r.publicFunc("GET /auth/callback", s.navWrap("auth", s.authCallback))
}

// embeddingBudget validates the embedding configuration and derives the chunk
// budget from it (WL-REQ-257): a model needs its context window declared, and
// no provider means the lexical-only default.
func embeddingBudget(cfg Config) (corpusindex.Budget, error) {
	if cfg.EmbeddingModel == "" {
		if cfg.EmbeddingContextTokens != "" {
			return corpusindex.Budget{}, errors.New("LODE_EMBEDDING_CONTEXT_TOKENS requires LODE_EMBEDDING_MODEL")
		}
		return corpusindex.DefaultBudget, nil
	}
	if cfg.EmbeddingContextTokens == "" {
		return corpusindex.Budget{}, errors.New("LODE_EMBEDDING_CONTEXT_TOKENS is required when LODE_EMBEDDING_MODEL is set")
	}
	n, err := strconv.Atoi(cfg.EmbeddingContextTokens)
	if err != nil || n <= 0 {
		return corpusindex.Budget{}, fmt.Errorf("LODE_EMBEDDING_CONTEXT_TOKENS: want a positive integer, got %q", cfg.EmbeddingContextTokens)
	}
	return corpusindex.BudgetFor(n), nil
}

// NewServer builds the worklode HTTP handlers. It returns two handlers: the
// public app handler (web UI, API, webhooks) and a separate admin handler
// (/healthz, /metrics). The admin handler is served on its own listener so
// health and metrics are never exposed through the public ingress; probes and
// in-cluster scraping hit the admin port directly.
//
// If cfg.BootstrapToken is set and the actors table is empty, it creates the
// initial admin actor (idempotent). A bootstrap failure is fatal: the server
// must not start half-configured.
func NewServer(st *store.Store, cfg Config) (http.Handler, http.Handler, error) {
	s := &server{
		st: st, cfg: cfg, log: slog.Default(),
	}
	s.cliCodes = newCLICodeStore(st.Now)
	s.consents = newConsentStore(st.Now)
	s.mcpCodes = newTTLStore[mcpCode](st.Now)
	s.bgCtx = cfg.BackgroundCtx
	if s.bgCtx == nil {
		s.bgCtx = context.Background()
	}

	reg := cfg.Metrics
	if reg == nil {
		reg = prometheus.NewRegistry()
	}

	// Normalised here as well as in serve.go, so an embedder that builds a
	// Config in Go — every test in this package included — cannot end up with
	// an unset or bogus environment. Empty becomes prod; anything but dev or
	// prod refuses the boot (WL-REQ-22).
	instanceEnv, err := ParseInstanceEnv(cfg.InstanceEnv)
	if err != nil {
		return nil, nil, err
	}
	s.cfg.InstanceEnv = instanceEnv

	if err := store.SetBranchTemplate(cfg.BranchTemplate); err != nil {
		return nil, nil, err
	}

	if cfg.IntakeProject != "" {
		if _, err := st.GetProject(context.Background(), cfg.IntakeProject); err != nil {
			return nil, nil, fmt.Errorf("LODE_INTAKE_PROJECT: project %q: %w", cfg.IntakeProject, err)
		}
	}

	// Instance configuration, read before anything serves: a flow decides
	// what a review demands, so a bad file fails the boot (see the field).
	// The 'worklode' actor owns every row the rules mint — WL-REQ-124 credits
	// the policy, not whoever filed the idea.
	s.flows, err = LoadApprovalFlows(cfg.ApprovalFlowsDir)
	if err != nil {
		return nil, nil, err
	}

	if cfg.OIDCIssuer != "" && cfg.OIDCClientID != "" {
		if err := cfg.requireWebSecrets("OIDC"); err != nil {
			return nil, nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		v, err := oidc.New(ctx, cfg.OIDCIssuer, cfg.OIDCClientID)
		if err != nil {
			return nil, nil, fmt.Errorf("configure oidc: %w", err)
		}
		s.oidc = v
	}

	if cfg.MCPPublicURL != "" {
		if s.oidc == nil {
			return nil, nil, fmt.Errorf("LODE_MCP_PUBLIC_URL requires OIDC: the MCP login runs through it")
		}
		if err := validateURL("LODE_MCP_PUBLIC_URL", cfg.MCPPublicURL); err != nil {
			return nil, nil, err
		}
	}

	if cfg.GitHubClientID != "" && cfg.GitHubClientSecret != "" {
		if err := cfg.requireWebSecrets("GitHub auth"); err != nil {
			return nil, nil, err
		}
		key, err := hex.DecodeString(cfg.TokenEncKey)
		if err != nil || len(key) != 32 {
			return nil, nil, fmt.Errorf("LODE_TOKEN_ENC_KEY must be 64 hex chars (32 bytes)")
		}
		tc, err := tokencrypt.New(key)
		if err != nil {
			return nil, nil, fmt.Errorf("configure token cipher: %w", err)
		}
		s.gh = githubauth.New(cfg.GitHubClientID, cfg.GitHubClientSecret)
		s.tokenCipher = tc
	}

	if s.oidc == nil && cfg.WebOpen {
		s.log.Warn("web UI is serving unauthenticated: no login provider is " +
			"configured and LODE_WEB_OPEN is set; every page and every " +
			"creation form is reachable by anyone who can reach this port")
	}

	appAuth, err := newAppAuth(cfg)
	if err != nil {
		return nil, nil, err
	}
	s.appAuth = appAuth

	// WL-SPEC-82's read surface, and the reader its server-side derivers need.
	// The service is always built — see the field comment — while the reader
	// exists only when the GitHub App does.
	s.overview = &overview.Service{Store: st, Graph: cfg.Graph}
	if appAuth != nil {
		s.repoReader = &storederive.GitHubReader{Auth: appAuth}
	}

	budget, err := embeddingBudget(cfg)
	if err != nil {
		return nil, nil, err
	}
	s.chunkBudget = budget

	planSoft, planHard, err := planBudget(cfg)
	if err != nil {
		return nil, nil, err
	}
	s.planSoft, s.planHard = planSoft, planHard

	if cfg.QueryEmbeddingURL != "" && cfg.EmbeddingURL == "" {
		return nil, nil, fmt.Errorf("LODE_QUERY_EMBEDDING_URL requires LODE_EMBEDDING_URL")
	}
	if cfg.EmbeddingURL != "" {
		if cfg.EmbeddingModel == "" {
			return nil, nil, fmt.Errorf("LODE_EMBEDDING_MODEL is required when LODE_EMBEDDING_URL is set")
		}
		embedMetrics := embed.NewMetrics(reg)
		s.embedder = &embed.OpenAI{
			URL: cfg.EmbeddingURL, Model: cfg.EmbeddingModel, Key: cfg.EmbeddingAPIKey,
			QueryPrefix: cfg.EmbeddingQueryPrefix, DocumentPrefix: cfg.EmbeddingDocumentPrefix,
			Metrics: embedMetrics,
		}
		// index_chunks.embedding is vector(768) (WL-REQ-254), so a provider of
		// any other width cannot store a single row. Refuse the boot rather
		// than fail every write of every convergence pass.
		if dim := s.embedder.Dim(); dim != store.IndexDim {
			return nil, nil, fmt.Errorf("embedding provider produces %d-wide vectors, the index stores %d", dim, store.IndexDim)
		}
		// At boot, before the first request and regardless of whether skill
		// sources are configured. Vectors from a previous provider are not
		// comparable with this one's, and dropping the sources (or swapping the
		// model on an instance that has none) leaves no sync to notice. Fatal
		// like the bootstrap below: refusing to start beats serving matches
		// from the wrong embedding space.
		if err := indexer.InvalidateOnProviderChange(context.Background(), st, s.embedder, s.log); err != nil {
			return nil, nil, fmt.Errorf("invalidate index vectors: %w", err)
		}

		s.queryEmbedder = s.embedder
		if cfg.QueryEmbeddingURL != "" {
			s.queryEmbedder = &embed.OpenAI{
				URL: cfg.QueryEmbeddingURL, Model: cfg.EmbeddingModel, Key: cfg.EmbeddingAPIKey,
				QueryPrefix: cfg.EmbeddingQueryPrefix, DocumentPrefix: cfg.EmbeddingDocumentPrefix,
				Metrics: embedMetrics,
			}
			// Same guard as embedder above: a query provider of the wrong
			// width would silently produce vectors store.Search's <=> can
			// never usefully compare.
			if dim := s.queryEmbedder.Dim(); dim != store.IndexDim {
				return nil, nil, fmt.Errorf("query embedding provider produces %d-wide vectors, the index stores %d", dim, store.IndexDim)
			}
		}
	}
	// A hung Jev call fails its node instead of the whole derive request.
	s.typesafe = &typesafe.Client{BaseURL: cfg.TypeSafeURL, APIKey: cfg.TypeSafeAPIKey, HTTP: &http.Client{Timeout: 20 * time.Second}, Metrics: typesafe.NewMetrics(reg)}
	s.typesafeModel = cmp.Or(cfg.TypeSafeModel, inlineref.JevModel)
	skillSources, err := skillsync.ParseSources(cfg.SkillSources)
	if err != nil {
		return nil, nil, fmt.Errorf("LODE_SKILL_SOURCES: %w", err)
	}
	if len(skillSources) > 0 {
		fetch := cfg.SkillFetchForTest
		if fetch == nil {
			if appAuth == nil {
				return nil, nil, fmt.Errorf("LODE_SKILL_SOURCES requires the GitHub App (LODE_GITHUB_APP_ID/LODE_GITHUB_APP_PRIVATE_KEY)")
			}
			fetch = appAuth.Tarball
		}
		s.skillSources = skillSources
		s.skillSyncer = &skillsync.Syncer{Store: st, Fetch: fetch, Log: s.log}
	}

	// Blob storage (WL-SPEC-78). The feature is off unless an endpoint and a
	// bucket are both named; the injected store is the test path and wins, so
	// a test never has to stand up an S3 endpoint to exercise the handlers.
	// NewS3 then requires the credentials as well, so a half-configured
	// deployment refuses to boot instead of serving 502s.
	switch {
	case cfg.BlobStoreForTest != nil:
		s.blobs = cfg.BlobStoreForTest
	case cfg.BlobEndpoint != "" && cfg.BlobBucket != "":
		bs, err := blobstore.NewS3(blobstore.S3Config{
			Endpoint:  cfg.BlobEndpoint,
			Bucket:    cfg.BlobBucket,
			Region:    cfg.BlobRegion,
			AccessKey: cfg.BlobAccessKey,
			SecretKey: cfg.BlobSecretKey,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("blob store: %w", err)
		}
		s.blobs = bs
	}
	// Fail the boot, not the first upload, on an unwritable spool directory:
	// a read-only root filesystem with no volume mounted there 500s every
	// upload while the pod reports healthy. Gated on s.blobs rather than on
	// BlobEndpoint because the injected test store spools the same way.
	if s.blobs != nil {
		if err := checkSpoolWritable(cfg.BlobSpoolDir); err != nil {
			return nil, nil, err
		}
	}

	if cfg.BootstrapToken != "" {
		if err := st.BootstrapAdmin(context.Background(), cfg.BootstrapToken); err != nil {
			return nil, nil, fmt.Errorf("bootstrap admin: %w", err)
		}
	}
	// After BootstrapAdmin: BootstrapAdmin no-ops once the actors table is
	// non-empty, so a service-actor insert ahead of it would silently skip
	// bootstrap on a fresh database (WL-545 regression).
	if err := st.EnsureServiceActor(context.Background(), flowActorID, "approval flow rules"); err != nil {
		return nil, nil, fmt.Errorf("ensure %s actor: %w", flowActorID, err)
	}

	s.initMetrics(reg)

	mux, err := s.registerRoutes(reg)
	if err != nil {
		return nil, nil, err
	}
	// After registration, never inside it: the set of nav destinations is only
	// complete once every route has been registered, so where a route sits
	// within registerRoutes cannot cost it its zero-series.
	s.initNavMetrics()

	// Admin handler: health and metrics on a dedicated listener, never routed
	// through the public ingress. No auth or request-metrics middleware — the
	// metrics endpoint must not count its own scrapes.
	admin := http.NewServeMux()
	admin.HandleFunc("GET /healthz", s.healthz)
	// Profiling, on the admin listener only — never reachable through the
	// public ingress. Index also serves /heap, /goroutine and the other named
	// profiles; Profile, Cmdline, Symbol and Trace need their own routes.
	admin.HandleFunc("GET /debug/pprof/", pprof.Index)
	admin.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	admin.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	admin.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	admin.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	// ContinueOnError: one failing collector (e.g. the store's lease query
	// timing out) must not 500 the whole scrape and take every other family
	// with it. Registry exposes promhttp_metric_handler_errors_total so a
	// persistently failing collector is still visible, and ErrorLog reports
	// what actually failed.
	admin.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{
		ErrorHandling: promhttp.ContinueOnError,
		Registry:      reg,
		ErrorLog:      slog.NewLogLogger(s.log.Handler(), slog.LevelError),
	}))

	// One sync at boot keeps the registry current with whatever landed on
	// skill-source branches while the server was down; webhook pushes cover
	// it live from here. Guarded on skillSyncer so a server with no skill
	// sources configured starts no background goroutine.
	if s.skillSyncer != nil {
		go s.runSkillSync(s.bgCtx, "boot")
	}

	// The doc-lifecycle subscriber (WL-RULE-179). Gated on the caller having
	// passed a background context rather than on s.bgCtx, which defaults to
	// context.Background(): the hundreds of tests that pass none stay
	// loop-free, while serve.go passes the process shutdown context, so
	// production wiring is free.
	if cfg.BackgroundCtx != nil {
		// context.Background(), not bgCtx: these two assertions are part of
		// starting up, so a shutdown racing the boot must fail the boot
		// rather than leave the loop running against a missing row.
		if err := st.EnsureEventSubscriber(context.Background(), docLifecycleSubscriber); err != nil {
			return nil, nil, fmt.Errorf("ensure %s subscriber: %w", docLifecycleSubscriber, err)
		}
		if err := st.EnsureServiceActor(context.Background(), watcherActorID, "doc-lifecycle watcher"); err != nil {
			return nil, nil, fmt.Errorf("ensure %s actor: %w", watcherActorID, err)
		}
		if err := st.EnsureEventSubscriber(context.Background(), specReconcilerSubscriber); err != nil {
			return nil, nil, fmt.Errorf("ensure %s subscriber: %w", specReconcilerSubscriber, err)
		}
		// The corpus convergence loop (WL-REQ-260), gated the same way and for
		// the same reason: it is a background loop with no configuration of
		// its own to switch it on. It runs with no embedding provider too,
		// writing the chunk text the lexical arm needs (WL-REQ-1718).
		go (&indexer.Indexer{
			Store: st, Embed: s.embedder, Metrics: indexer.NewMetrics(reg), Log: s.log,
			Budget: s.chunkBudget,
		}).Loop(cfg.BackgroundCtx, cfg.IndexInterval)

		// The branch-rules refresh loop (WL-REQ-1340). Also needs the
		// App: with no GitHub credentials there is nothing to read, so the
		// fact stays unknown and readers treat it as "no queue".
		if appAuth != nil {
			s.branchRulesKick = make(chan struct{}, 1)
			go s.branchRulesLoop(cfg.BackgroundCtx)
			// The merge status (WL-REQ-1901), which needs the App as well.
			poster := &mergeStatusPoster{s: s, retries: map[string]mergeStatusRetry{}}
			go lockSweepLoop(cfg.BackgroundCtx, cmp.Or(cfg.EventPoll, mergeStatusEvery), poster.post)
		}

		// The body lock sweep (WL-REQ-1868), gated like the loops above.
		go lockSweepLoop(cfg.BackgroundCtx, lockSweepEvery, s.sweepLocks)

		// The OTLP forward loop ((WL-REQ-1236)). Gated like the loops above; with
		// no upstream configured otlpForward is nil and Run returns at once.
		go s.otlpForward.Run(cfg.BackgroundCtx)

		s.watcherMetrics = watcher.NewMetrics(reg)
		s.reconcilerMetrics = newReconcilerMetrics(reg)
		// One registration of the eventbus instruments, shared by both
		// subscriber loops below: their labels carry the subscriber name, so
		// one *eventbus.Metrics serves both. The horizon collector in
		// metrics.go registers a different family (worklode_event_log_horizon_id),
		// so neither collides with it.
		busMetrics := eventbus.NewMetrics(reg, st)
		go func() {
			err := eventbus.Run(cfg.BackgroundCtx, eventbus.Options{
				Store:   st,
				Name:    docLifecycleSubscriber,
				Handler: s.handleDocLifecycle,
				Poll:    cfg.EventPoll,
				Metrics: busMetrics,
				Log:     s.log,
			})
			// Run always ends with an error; context.Canceled is the ordinary
			// shutdown path and anything else means the subscriber stopped
			// consuming while the server kept serving — a silent stall unless
			// it is said out loud.
			if err != nil && !errors.Is(err, context.Canceled) {
				s.log.Error("doc-lifecycle subscriber stopped", "err", err)
			}
		}()
		go func() {
			err := eventbus.Run(cfg.BackgroundCtx, eventbus.Options{
				Store:   st,
				Name:    specReconcilerSubscriber,
				Handler: s.handleSpecReconcile,
				Poll:    cfg.EventPoll,
				Metrics: busMetrics,
				Log:     s.log,
			})
			if err != nil && !errors.Is(err, context.Canceled) {
				s.log.Error("spec-reconciler subscriber stopped", "err", err)
			}
		}()
		// The archive subscriber (WL-REQ-1894), only with an exporter.
		if cfg.ArchiveExporter != nil {
			if err := st.EnsureEventSubscriber(context.Background(), archive.Subscriber); err != nil {
				return nil, nil, fmt.Errorf("ensure %s subscriber: %w", archive.Subscriber, err)
			}
			arc := archive.New(cfg.ArchiveExporter, archive.NewMetrics(reg))
			go func() {
				err := eventbus.Run(cfg.BackgroundCtx, eventbus.Options{
					Store:   st,
					Name:    archive.Subscriber,
					Handler: arc.Handle,
					Poll:    cfg.EventPoll,
					Metrics: busMetrics,
					Log:     s.log,
				})
				if err != nil && !errors.Is(err, context.Canceled) {
					s.log.Error("archive subscriber stopped", "err", err)
				}
				sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = arc.Shutdown(sctx)
			}()
			// The event retention sweep (WL-REQ-1895) runs only beside
			// the archive, so an instance with no archive keeps every event.
			retention := newRetentionMetrics(reg, cfg.EventRetention)
			go lockSweepLoop(cfg.BackgroundCtx, eventRetentionEvery, func(ctx context.Context) {
				s.sweepEvents(ctx, cfg.EventRetention, retention)
			})
		}
	}

	return s.observe(mux), admin, nil
}

// runSkillSync serializes full syncs via skillSyncMu. A trigger that arrives
// while one is already running does not queue behind it (that could pile up
// unboundedly under a busy source); it instead sets skillSyncPending so the
// in-flight run does one more pass once it finishes. Without this, a push
// landing mid-sync would be silently dropped — its content never re-checked
// until the next trigger or a restart, which on a quiet repo can be never.
func (s *server) runSkillSync(ctx context.Context, reason string) {
	if s.skillSyncer == nil {
		return
	}
	if !s.skillSyncMu.TryLock() {
		s.skillSyncPending.Store(true)
		return
	}
	defer s.skillSyncMu.Unlock()
	for {
		s.skillSyncPending.Store(false)
		s.syncOnce(ctx, reason)
		if !s.skillSyncPending.CompareAndSwap(true, false) {
			return
		}
		reason += " (coalesced)"
	}
}

// syncOnce runs a single bounded sync pass, records its metrics, and logs
// its outcome.
func (s *server) syncOnce(ctx context.Context, reason string) {
	ctx, cancel := context.WithTimeout(ctx, skillSyncTimeout)
	defer cancel()
	start := time.Now()
	sum, err := s.skillSyncer.SyncAll(ctx, s.skillSources)
	s.observeSkillSync(sum, err, time.Since(start))
	if err != nil {
		// Error, matching the HTTP path: a background failure has no caller
		// watching a response, so the log is the only signal there is.
		s.log.Error("skill sync failed", "reason", reason, "err", err)
		return
	}
	s.log.Info("skill sync", "reason", reason, "synced", sum.Synced,
		"changed", sum.Changed, "deleted", sum.Deleted)
}

func (s *server) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, model.HealthResponse{Status: "ok"})
}

// statusWriter captures the response status for logging and metrics.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap exposes the wrapped writer to http.ResponseController, which walks
// the Unwrap chain to find the optional interfaces net/http's own writer
// implements.
//
// Without it, nothing served by this server can stream. Embedding an
// interface promotes only that interface's methods, so *statusWriter is not
// an http.Flusher no matter what it wraps — and observe wraps every single
// request in one. A handler that flushed would silently buffer instead,
// which for a server-sent-event stream means the client sees nothing until
// the connection closes.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// routeLabel returns the matched mux pattern without its method prefix
// (r.Pattern is set by ServeMux during routing), or "unmatched".
func routeLabel(r *http.Request) string {
	p := r.Pattern
	if p == "" {
		return "unmatched"
	}
	if i := strings.IndexByte(p, ' '); i >= 0 {
		p = p[i+1:]
	}
	return p
}

// observe logs and counts one request. Logging and metrics were two
// middlewares, so every request — SSE streams included — was wrapped in a
// statusWriter and timed twice for what is one measurement.
func (s *server) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(sw, r)
		elapsed := time.Since(start)
		route := routeLabel(r)
		s.requests.WithLabelValues(r.Method, route, strconv.Itoa(sw.status)).Inc()
		s.durations.WithLabelValues(r.Method, route).Observe(elapsed.Seconds())
		s.log.Info("http request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", sw.status,
			"duration", elapsed,
		)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Default().Error("encode response", "err", err)
	}
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, model.ErrorResponse{Error: msg})
}

// maxAPIBody caps /api/v1 request bodies at 1 MiB; larger bodies get 413.
const maxAPIBody = 1 << 20

// readJSON decodes the request body into v, rejecting unknown fields and
// capping the body at maxAPIBody. Write its error with writeBodyErr so an
// over-limit body maps to 413.
func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxAPIBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

// writeBodyErr writes the response for a readJSON error: 413 for an
// over-limit body, 400 for anything else.
func writeBodyErr(w http.ResponseWriter, err error) {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		writeErr(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	writeErr(w, http.StatusBadRequest, err.Error())
}

// queryDecoder reads a model params struct's query tags. One instance:
// the decoder caches struct layouts and is safe for concurrent use.
var queryDecoder = func() *form.Decoder {
	d := form.NewDecoder()
	d.SetTagName("query")
	d.SetMode(form.ModeExplicit)
	return d
}()

// readQuery decodes r's query string into v, a pointer to one of
// internal/model's params structs. A value that does not parse as the
// field's type is an error naming the parameter; the caller answers 400.
// Unknown parameters are ignored, as they were before.
func readQuery(r *http.Request, v any) error {
	err := queryDecoder.Decode(v, r.URL.Query())
	var de form.DecodeErrors
	if errors.As(err, &de) {
		names := slices.Sorted(maps.Keys(de))
		parts := make([]string, 0, len(names))
		for _, n := range names {
			msg := de[n].Error()
			if _, after, ok := strings.Cut(msg, "ERROR:"); ok {
				msg = after
			}
			parts = append(parts, n+": "+msg)
		}
		return errors.New(strings.Join(parts, "; "))
	}
	return err
}

// mapStoreErr writes the HTTP response for a store error: ErrNotFound → 404,
// ErrForbidden → 403, ErrBadTransition/ErrCycle/ErrInvalidInput → 422,
// ErrLeased/ErrBlocked/ErrRepoTaken/ErrEdgeExists/ErrDocExists/
// ErrRevisionExists/ErrReferenceExists/ErrActorExists/ErrProjectExists/
// ErrReviewOpen/ErrReviewerLocked → 409,
// ErrUnknownBlob → 422, anything else → 500 with a generic body (the detail
// is logged, not leaked).
func (s *server) mapStoreErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	// A refusal about this row, not about the endpoint: the document accept
	// and transfer gates (WL-REQ-170) admit only the owner, whatever role the
	// caller holds. The message is the store's, because "someone else owns
	// it" is what the caller has to act on.
	case errors.Is(err, store.ErrForbidden):
		writeErr(w, http.StatusForbidden, err.Error())
	// A body citing a hash with no blob row: user error, not a server fault.
	// Matched on the sentinel and not on the constraint name, because the
	// other direction of that same FK -- a GC deleting a blob a task still
	// references -- is a server bug that has to stay a logged 500.
	case errors.Is(err, store.ErrBadTransition),
		errors.Is(err, store.ErrCycle),
		errors.Is(err, store.ErrUnknownBlob),
		errors.Is(err, store.ErrInvalidInput):
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
	// The name names several skills: the caller has to qualify it, and the
	// store's message lists the candidates they must choose between.
	case errors.Is(err, store.ErrAmbiguousSkill):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrLeased),
		errors.Is(err, store.ErrBlocked),
		errors.Is(err, store.ErrRepoTaken),
		errors.Is(err, store.ErrKeyTaken),
		errors.Is(err, store.ErrRefTaken),
		errors.Is(err, store.ErrEdgeExists),
		errors.Is(err, store.ErrDocExists),
		errors.Is(err, store.ErrRevisionExists),
		errors.Is(err, store.ErrVersionMismatch),
		errors.Is(err, store.ErrReferenceExists),
		errors.Is(err, store.ErrActorExists),
		errors.Is(err, store.ErrProjectExists),
		errors.Is(err, store.ErrRuleCovered),
		errors.Is(err, store.ErrNotShared),
		errors.Is(err, store.ErrStaleRevision),
		errors.Is(err, store.ErrProcess),
		errors.Is(err, store.ErrProjectClosed),
		errors.Is(err, store.ErrReviewOpen),
		errors.Is(err, store.ErrReviewerLocked):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		s.log.Error("internal error", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	}
}

// recordEvent is the shared body of every non-document mutation: a random
// external id, v marshalled as the event payload, and apply inside
// RecordEvent so the write and its event commit together. It returns the
// error for the caller to map with mapStoreErr — a failed id or marshal is
// the same internal error it was when each handler spelled the three steps
// out itself. Document mutations use recordDocEvent, which additionally names
// the op and wraps the payload with the acting subject.
func (s *server) recordEvent(ctx context.Context, source, eventType string, v any,
	apply func(tx *sql.Tx, eventID int64) error) error {
	extID, err := randomExternalID()
	if err != nil {
		return err
	}
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, _, err = s.st.RecordEvent(ctx, source, extID, eventType, payload, apply)
	return err
}

// recordTaskEvent is recordEvent for an event about one task: the payload is
// v's JSON object with "task" set to the task id, the key every task-scoped
// payload names its subject under (WL-RULE-179), so GET /api/v1/events
// attributes the event without a second read of state_log. v may be nil for
// an event whose payload is the attribution and nothing else.
//
// Events whose task id is minted inside the transaction (task.created)
// cannot use this — nothing knows the id yet when the
// payload is marshalled. They call store.AttributeEventToTask from apply
// instead.
func (s *server) recordTaskEvent(ctx context.Context, source, eventType, taskID string, v any,
	apply func(tx *sql.Tx, eventID int64) error) error {
	fields := map[string]json.RawMessage{}
	if v != nil {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &fields); err != nil {
			return fmt.Errorf("%s payload is not a JSON object: %w", eventType, err)
		}
	}
	id, err := json.Marshal(taskID)
	if err != nil {
		return err
	}
	fields["task"] = id
	return s.recordEvent(ctx, source, eventType, fields, apply)
}

// randomExternalID returns a random hex string used as the (source,
// external_id) identity for server-originated events.
func randomExternalID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate external id: %w", err)
	}
	return hex.EncodeToString(b), nil
}
