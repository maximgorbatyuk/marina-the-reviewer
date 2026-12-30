package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/ai"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/buildinfo"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/usage"
)

// Baseline pins the source contract revision used by compatibility metadata.
const Baseline = "acd37b498f1c9367b4044e8f9d5ad55b90617e59"

// ErrUnknownRequestOutcome marks an interrupted request whose response could not be verified.
var ErrUnknownRequestOutcome = errors.New("a previous request has an unknown outcome")

// ErrMissingRunState marks a run that cannot safely be started again without its state.
var ErrMissingRunState = errors.New("saved run has no state; a previous request may have been sent")

// ConfigurationError separates invalid execution configuration from provider and contract failures.
type ConfigurationError struct{ Message string }

func (e *ConfigurationError) Error() string { return e.Message }

// Producer identifies the binary that wrote a persisted review document.
type Producer struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

// Compatibility records contract and schema identities so incompatible documents can be rejected.
type Compatibility struct {
	BaselineCommit          string `json:"baselineCommit"`
	ProtocolVersion         int    `json:"protocolVersion"`
	ValidationPolicyVersion int    `json:"validationPolicyVersion"`
	ResponseSchemaSha256    string `json:"responseSchemaSha256"`
	ProtocolSha256          string `json:"protocolSha256"`
}

// Contract returns the contract identities embedded in documents produced by this binary.
func Contract() Compatibility {
	return Compatibility{Baseline, 3, 2, review.Hash(string(review.ResponseSchema())), review.Hash(strings.TrimPrefix(review.SystemPrompt(""), "\n\n"))}
}

// Snapshot wraps pinned source data with producer and compatibility metadata.
type Snapshot struct {
	SchemaVersion int             `json:"schemaVersion"`
	Kind          string          `json:"kind"`
	Producer      Producer        `json:"producer"`
	Compatibility Compatibility   `json:"compatibility"`
	Snapshot      review.Snapshot `json:"snapshot"`
	Task          json.RawMessage `json:"task"`
}

// Document wraps analysis data with the task and compatibility metadata needed for planning.
type Document struct {
	SchemaVersion int             `json:"schemaVersion"`
	Kind          string          `json:"kind"`
	Producer      Producer        `json:"producer"`
	Compatibility Compatibility   `json:"compatibility"`
	Document      review.Document `json:"document"`
	Task          json.RawMessage `json:"task"`
}

// AIPlanVersion identifies the native plan format used by AI-only reviews.
const AIPlanVersion = 1

// StaticPlanVersion requires the static decision in a native plan.
const StaticPlanVersion = 2

// Plan binds source, routing, and prepared batches for validated execution and resume.
type Plan struct {
	SchemaVersion   int                 `json:"schemaVersion"`
	Kind            string              `json:"kind"`
	Producer        Producer            `json:"producer"`
	Compatibility   Compatibility       `json:"compatibility"`
	RunID           string              `json:"runId"`
	PassID          string              `json:"passId"`
	Document        review.Document     `json:"document"`
	Route           config.Route        `json:"route"`
	Prepared        review.PreparedPlan `json:"prepared"`
	DeadlineSeconds int                 `json:"deadlineSeconds"`
	Static          *StaticStage        `json:"static,omitempty"`
	bundle          *BundleStore
}

// Attempt records timing and outcome metadata without requiring the full provider payload.
type Attempt struct {
	WorkID              string    `json:"workId"`
	Role                string    `json:"role"`
	Provider            string    `json:"provider"`
	Model               string    `json:"model"`
	Phase               string    `json:"phase"`
	Number              int       `json:"number"`
	StartedAt           time.Time `json:"startedAt"`
	ElapsedMilliseconds int64     `json:"elapsedMilliseconds"`
	Code                string    `json:"code"`
	FinishReason        string    `json:"finishReason,omitempty"`
	Usage               ai.Usage  `json:"usage"`
	Channel             string    `json:"channel,omitempty"`
	InputSha256         string    `json:"inputSha256"`
	ParentWorkID        string    `json:"parentWorkId,omitempty"`
}

// Result binds validated findings to their run identity and execution attempts.
type Result struct {
	SchemaVersion int                `json:"schemaVersion"`
	Kind          string             `json:"kind"`
	Producer      Producer           `json:"producer"`
	Compatibility Compatibility      `json:"compatibility"`
	RunID         string             `json:"runId"`
	PassID        string             `json:"passId"`
	Status        string             `json:"status"`
	Result        review.BatchResult `json:"result"`
	Attempts      []Attempt          `json:"attempts"`
}

type work struct {
	ID         string               `json:"id"`
	Role       string               `json:"role"`
	Prepared   review.PreparedBatch `json:"prepared"`
	Attempts   int                  `json:"attempts"`
	RepairUsed bool                 `json:"repairUsed"`
	Correction string               `json:"correction,omitempty"`
	InFlight   bool                 `json:"inFlight"`
	Superseded bool                 `json:"superseded"`
	Failure    string               `json:"failure,omitempty"`
	Result     *review.BatchResult  `json:"result,omitempty"`
	ParentID   string               `json:"parentId,omitempty"`
}

type modelOutput struct {
	WorkID  string `json:"workId"`
	Attempt int    `json:"attempt"`
	Output  string `json:"output"`
}

type state struct {
	Works           []work           `json:"works"`
	Attempts        []Attempt        `json:"attempts"`
	Outputs         []modelOutput    `json:"outputs"`
	StartedAt       time.Time        `json:"startedAt"`
	ArchiveAttempts []ArchiveAttempt `json:"archiveAttempts,omitempty"`
}

// Identity identifies this binary in persisted review artifacts.
func Identity() Producer { return Producer{"marinadoreview", buildinfo.Version, buildinfo.Commit} }

// UUID creates a random run identity without relying on provider or repository state.
func UUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("operating system random source failed")
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// WrapSnapshot adds producer and contract metadata to pinned source data.
func WrapSnapshot(snapshot review.Snapshot, task json.RawMessage) Snapshot {
	if len(task) == 0 {
		task = json.RawMessage("null")
	}
	return Snapshot{1, "ReviewSnapshot", Identity(), Contract(), snapshot, task}
}

// Build uses a background context for callers without cancellation support.
func Build(snapshot Snapshot, route config.Route, prompt string) (Plan, error) {
	return BuildContext(context.Background(), snapshot, route, prompt)
}

// BuildContext analyzes a pinned snapshot and prepares a plan within the selected provider limits.
func BuildContext(ctx context.Context, snapshot Snapshot, route config.Route, prompt string) (Plan, error) {
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	if snapshot.SchemaVersion != 1 || snapshot.Kind != "ReviewSnapshot" || snapshot.Compatibility != Contract() {
		return Plan{}, errors.New("unsupported snapshot document")
	}
	if err := review.ValidateSnapshotContext(ctx, snapshot.Snapshot); err != nil {
		return Plan{}, err
	}
	doc, err := review.AnalyzeContext(ctx, snapshot.Snapshot)
	if err != nil {
		return Plan{}, err
	}
	return BuildDocumentContext(ctx, doc, route, prompt, snapshot.Task)
}

func options(provider config.ProviderSnapshot, prompt string, task json.RawMessage) review.PlanOptions {
	outputTokens := provider.Profile.MaximumOutputTokens
	if outputTokens == 0 {
		outputTokens = review.DefaultOutputBudget(provider.Profile.ContextLength, provider.Name)
	}
	return review.PlanOptions{SystemPrompt: prompt, ContextLength: provider.Profile.ContextLength, OutputTokens: outputTokens, Provider: provider.Name, Task: task,
		TextSchemaOnly: provider.Profile.ResponseFormat == "json_object" && review.ResponseContractPrompt(prompt) == prompt}
}

// BuildDocument uses a background context for callers without cancellation support.
func BuildDocument(document review.Document, route config.Route, prompt string, task json.RawMessage) (Plan, error) {
	return BuildDocumentContext(context.Background(), document, route, prompt, task)
}

// BuildDocumentContext prepares validated analysis data for execution within provider token limits.
func BuildDocumentContext(ctx context.Context, document review.Document, route config.Route, prompt string, task json.RawMessage) (Plan, error) {
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	if err := config.ValidateRoute(route); err != nil {
		return Plan{}, err
	}
	prepared, err := review.PlanContext(ctx, document, options(route.Primary, review.ResponseContractPrompt(prompt), task))
	if err != nil {
		return Plan{}, err
	}
	if err = ctx.Err(); err != nil {
		return Plan{}, err
	}
	return Plan{SchemaVersion: AIPlanVersion, Kind: "ReviewPlan", Producer: Identity(), Compatibility: Contract(), RunID: UUID(), PassID: UUID(), Document: document, Route: route, Prepared: prepared, DeadlineSeconds: 3600}, nil
}

// Validate uses a background context for callers without cancellation support.
func (p Plan) Validate() error {
	return p.ValidateContext(context.Background())
}

// ValidateContext rejects altered or inconsistent plan data before provider execution.
func (p Plan) ValidateContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.Kind != "ReviewPlan" || p.Compatibility != Contract() || p.Prepared.Version != 3 || p.Prepared.Purpose != review.ArchitectureReview || p.DeadlineSeconds < 1 || p.DeadlineSeconds > 86400 {
		return errors.New("unsupported review plan")
	}
	if err := p.ValidateStaticStageContext(ctx); err != nil {
		return err
	}
	if err := config.ValidateRoute(p.Route); err != nil {
		return err
	}
	if _, err := review.FindingID(p.RunID, p.PassID, ""); err != nil {
		return errors.New("invalid plan identity")
	}
	if p.Prepared.GraphSha256 != p.Document.Graph.Sha256 {
		return errors.New("plan graph identity mismatch")
	}
	for _, b := range p.Prepared.Batches {
		if err := ctx.Err(); err != nil {
			return err
		}
		serialized, err := review.SerializeInputContext(ctx, b.Input)
		if err != nil {
			return err
		}
		if b.Input.Version != 3 || b.Input.Purpose != review.ArchitectureReview || b.InputSha256 != review.Hash(b.UserPrompt) || b.UserPrompt != serialized || b.Input.Graph.Sha256 != p.Prepared.GraphSha256 || b.Input.Batch.GraphSha256 != p.Prepared.GraphSha256 {
			return errors.New("prepared batch identity mismatch")
		}
		schema := review.ResponseSchema()
		if options(p.Route.Primary, b.SystemPrompt, b.Input.Task).TextSchemaOnly {
			schema = nil
		}
		count, err := review.CountTokensContext(ctx, b.SystemPrompt, b.UserPrompt, schema)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if b.Budget.ContextLength != p.Route.Primary.Profile.ContextLength || b.MaximumOutputTokens < 1 || b.MaximumOutputTokens != b.Budget.ReservedOutputTokens || count.TemplatedInputTokens > b.Budget.AvailableUserInputTokens || b.MaximumOutputTokens+count.TemplatedInputTokens+count.SchemaReserveTokens >= b.Budget.ContextLength {
			return errors.New("prepared batch exceeds its provider budget")
		}
	}
	prompt := ""
	var task json.RawMessage
	if len(p.Prepared.Batches) > 0 {
		prompt = p.Prepared.Batches[0].SystemPrompt
		task = p.Prepared.Batches[0].Input.Task
	}
	planOptions := options(p.Route.Primary, prompt, task)
	outputBudgets := []int{planOptions.OutputTokens}
	if p.Route.Primary.Profile.MaximumOutputTokens == 0 {
		// Older plans can have a different reserve for each batch.
		outputBudgets = append(outputBudgets, 0)
	}
	sourcePrepared := false
	for _, outputTokens := range outputBudgets {
		planOptions.OutputTokens = outputTokens
		expected, err := review.PlanContext(ctx, p.Document, planOptions)
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if err != nil {
			continue
		}
		sourcePrepared = true
		equal, err := preparedPlansEqualContext(ctx, expected, p.Prepared, canonicalValuesEqualContext)
		if err != nil || equal {
			return err
		}
	}
	if !sourcePrepared {
		return errors.New("plan source cannot be prepared")
	}
	return errors.New("prepared plan differs from its source document or provider budget; re-plan the input")
}

type canonicalValueComparison func(context.Context, any, any) (bool, error)

type graphCollectionKey struct {
	nodes                                 *review.GraphNode
	edges                                 *review.GraphEdge
	limitations                           *string
	nodeCount, edgeCount, limitationCount int
	nodesNil, edgesNil, limitationsNil    bool
}

func graphCollections(graph review.Graph) graphCollectionKey {
	key := graphCollectionKey{nodeCount: len(graph.Nodes), edgeCount: len(graph.Edges), limitationCount: len(graph.Limitations), nodesNil: graph.Nodes == nil, edgesNil: graph.Edges == nil, limitationsNil: graph.Limitations == nil}
	if len(graph.Nodes) > 0 {
		key.nodes = &graph.Nodes[0]
	}
	if len(graph.Edges) > 0 {
		key.edges = &graph.Edges[0]
	}
	if len(graph.Limitations) > 0 {
		key.limitations = &graph.Limitations[0]
	}
	return key
}

func preparedPlansEqualContext(ctx context.Context, expected, actual review.PreparedPlan, compare canonicalValueComparison) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if len(expected.Batches) != len(actual.Batches) || (expected.Batches == nil) != (actual.Batches == nil) {
		return false, nil
	}
	a, b := expected, actual
	a.Batches, b.Batches = nil, nil
	if equal, err := compare(ctx, a, b); err != nil || !equal {
		return equal, err
	}
	seen := map[[2]graphCollectionKey]bool{}
	for index := range expected.Batches {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		left, right := expected.Batches[index], actual.Batches[index]
		leftGraph, rightGraph := left.Input.Graph, right.Input.Graph
		leftHeader, rightHeader := leftGraph, rightGraph
		leftHeader.Nodes, leftHeader.Edges, leftHeader.Limitations = nil, nil, nil
		rightHeader.Nodes, rightHeader.Edges, rightHeader.Limitations = nil, nil, nil
		if equal, err := compare(ctx, leftHeader, rightHeader); err != nil || !equal {
			return equal, err
		}
		key := [2]graphCollectionKey{graphCollections(leftGraph), graphCollections(rightGraph)}
		if !seen[key] {
			if equal, err := canonicalSlicesEqualContext(ctx, leftGraph.Nodes, rightGraph.Nodes, compare); err != nil || !equal {
				return equal, err
			}
			if equal, err := canonicalSlicesEqualContext(ctx, leftGraph.Edges, rightGraph.Edges, compare); err != nil || !equal {
				return equal, err
			}
			if equal, err := canonicalSlicesEqualContext(ctx, leftGraph.Limitations, rightGraph.Limitations, compare); err != nil || !equal {
				return equal, err
			}
			seen[key] = true
		}
		left.Input.Graph, right.Input.Graph = review.Graph{}, review.Graph{}
		if equal, err := compare(ctx, left, right); err != nil || !equal {
			return equal, err
		}
	}
	return true, ctx.Err()
}

func canonicalSlicesEqualContext[T any](ctx context.Context, expected, actual []T, compare canonicalValueComparison) (bool, error) {
	if len(expected) != len(actual) || (expected == nil) != (actual == nil) {
		return false, nil
	}
	for index := range expected {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if equal, err := compare(ctx, expected[index], actual[index]); err != nil || !equal {
			return equal, err
		}
	}
	return true, nil
}

func canonicalValuesEqualContext(ctx context.Context, expected, actual any) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	a, err := json.Marshal(expected)
	if cancellation := ctx.Err(); cancellation != nil {
		return false, cancellation
	}
	if err != nil {
		return false, err
	}
	b, err := json.Marshal(actual)
	if cancellation := ctx.Err(); cancellation != nil {
		return false, cancellation
	}
	if err != nil {
		return false, err
	}
	return bytes.Equal(a, b), nil
}

// Run executes a validated plan while persisting enough state to resume interrupted work.
func Run(ctx context.Context, plan Plan, cfg config.Config, directory string) (Result, error) {
	return runObserved(ctx, plan, cfg, directory, nil, nil)
}

// ErrIncompleteReview reports that execution ended without a complete validated review.
var ErrIncompleteReview = errors.New("review is incomplete; inspect result limitations and the private run journal")

// RunObserved reports in-memory progress while preserving the standard execution path.
func RunObserved(ctx context.Context, plan Plan, cfg config.Config, directory string, observer func(Progress)) (Result, error) {
	return runObserved(ctx, plan, cfg, directory, observer, nil)
}

// RunWithDetails returns the redacted prompts and execution times for a local report.
func RunWithDetails(ctx context.Context, plan Plan, cfg config.Config, directory string) (Result, RunDetails, error) {
	var details RunDetails
	result, err := runObserved(ctx, plan, cfg, directory, nil, &details)
	details.FinishedAt = time.Now()
	return result, details, err
}

func runObserved(ctx context.Context, plan Plan, cfg config.Config, directory string, observer func(Progress), details *RunDetails) (result Result, runErr error) {
	if err := plan.ValidateContext(ctx); err != nil {
		return Result{}, err
	}
	var planHash string
	var codec runstore.Codec
	var planBytes []byte
	var err error
	if plan.bundle != nil {
		planHash = plan.bundle.Manifest.PlanHash
		codec = contextBundleCodec{ctx, plan.bundle}
		planBytes, err = plan.bundle.PlanBytesContext(ctx)
	} else {
		var encoded []byte
		encoded, err = json.Marshal(plan)
		planHash = review.Hash(string(encoded))
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Result{}, err
		}
		return Result{}, errors.New("plan cannot be serialized")
	}
	if err = ctx.Err(); err != nil {
		return Result{}, err
	}
	store, err := runstore.OpenWithCodec(directory, planHash, codec)
	if err != nil {
		return Result{}, err
	}
	defer store.Close()
	if err = ctx.Err(); err != nil {
		return Result{}, err
	}
	s := state{Works: []work{}, Attempts: []Attempt{}, Outputs: []modelOutput{}, StartedAt: time.Now().UTC()}
	err = store.Read(&s)
	newRun := errors.Is(err, os.ErrNotExist)
	if err != nil && !newRun {
		return Result{}, err
	}
	if newRun {
		// A saved plan predates the first request, including requests without a durable outcome.
		for _, name := range []string{"plan.json", "events.jsonl"} {
			if _, err := os.Lstat(filepath.Join(directory, name)); err == nil {
				return Result{}, ErrMissingRunState
			} else if !errors.Is(err, os.ErrNotExist) {
				return Result{}, errors.New("saved run files could not be checked")
			}
		}
	}
	if plan.bundle != nil {
		err = runstore.AtomicBytesContext(ctx, filepath.Join(directory, "plan.json"), planBytes)
	} else {
		err = runstore.AtomicJSONContext(ctx, filepath.Join(directory, "plan.json"), plan)
	}
	if err != nil {
		return Result{}, err
	}
	if err = ctx.Err(); err != nil {
		return Result{}, err
	}
	if newRun {
		for _, b := range plan.Prepared.Batches {
			if err = ctx.Err(); err != nil {
				return Result{}, err
			}
			s.Works = append(s.Works, work{ID: UUID(), Role: "primary", Prepared: b})
		}
		if err = ctx.Err(); err != nil {
			return Result{}, err
		}
		if err = store.Write(s); err != nil {
			return Result{}, err
		}
	}
	if err = validateSavedResultsContext(ctx, plan, s); err != nil {
		return Result{}, err
	}
	tokens := map[string]string{}
	pending := false
	for _, w := range s.Works {
		if err = ctx.Err(); err != nil {
			return Result{}, err
		}
		if !w.Superseded && w.Result == nil && w.Failure == "" && !w.InFlight {
			pending = true
		}
	}
	if pending {
		providers := []config.ProviderSnapshot{plan.Route.Primary}
		if plan.Route.Fallback != nil {
			providers = append(providers, *plan.Route.Fallback)
		}
		for _, provider := range providers {
			if err = ctx.Err(); err != nil {
				return Result{}, err
			}
			token, e := config.ResolveToken(provider, cfg, plan.Route.RuntimeSecrets)
			if e != nil {
				return Result{}, &ConfigurationError{Message: e.Error()}
			}
			tokens[provider.Name] = token
		}
	}
	if s.StartedAt.IsZero() {
		return Result{}, errors.New("saved run has no execution deadline")
	}
	if details != nil {
		defer func() { *details = runDetails(s) }()
	}
	if newRun || pending {
		statistics := usage.Review{RunID: plan.RunID, PassID: plan.PassID, PlanHash: planHash, StartedAt: s.StartedAt, Status: "unfinished"}
		usage.RecordReview(ctx, statistics)
		ctx = usage.WithReview(ctx, plan.RunID, plan.PassID)
		defer func() {
			ended := time.Now().UTC()
			statistics.FinishedAt = &ended
			statistics.Status = result.Status
			if errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
				statistics.Status = "canceled"
			} else if statistics.Status == "" {
				statistics.Status = "failed"
			}
			aggregate := result
			if aggregate.Kind == "" {
				aggregate = finish(plan, s)
			}
			statistics.CheckedBlocks = int64(len(aggregate.Result.CheckedBlockIDs))
			for _, finding := range aggregate.Result.Findings {
				switch finding.Severity {
				case 1:
					statistics.WarningFindings++
				case 2:
					statistics.ErrorFindings++
				case 3:
					statistics.CriticalFindings++
				}
			}
			usage.RecordReview(ctx, statistics)
		}()
	}
	runCtx, cancel := context.WithDeadline(ctx, s.StartedAt.Add(time.Duration(plan.DeadlineSeconds)*time.Second))
	defer cancel()
	ctx = runCtx
	emit := func(event Progress) {
		if observer != nil {
			event.Completed, event.Total = progressCounts(s.Works)
			observer(event)
		}
	}
	for i := 0; i < len(s.Works); i++ {
		if err = ctx.Err(); err != nil {
			return finish(plan, s), err
		}
		w := &s.Works[i]
		if w.Superseded || w.Result != nil || w.Failure != "" {
			continue
		}
		if w.InFlight {
			w.Failure = "interrupted_request: request outcome is unknown; inspect the private journal and start a new run to retry"
			w.InFlight = false
			if err = store.Write(s); err != nil {
				return Result{}, err
			}
			continue
		}
		if ctx.Err() != nil {
			return finish(plan, s), ctx.Err()
		}
		provider := plan.Route.Primary
		if w.Role == "fallback" {
			if plan.Route.Fallback == nil {
				return Result{}, errors.New("saved fallback is unavailable")
			}
			provider = *plan.Route.Fallback
		}
		token := tokens[provider.Name]
		system := review.ResponseContractPrompt(w.Prepared.SystemPrompt)
		schema := review.ResponseSchema()
		wireSchema := schema
		if provider.Profile.ResponseFormat == "json_object" {
			wireSchema = nil
		}
		for w.Attempts < provider.Profile.MaximumAttempts || w.Correction != "" {
			if err = ctx.Err(); err != nil {
				return finish(plan, s), err
			}
			phase := "review"
			user := w.Prepared.UserPrompt
			if w.Correction != "" {
				phase = "correction"
				user = w.Correction
			}
			if system != w.Prepared.SystemPrompt {
				fits, budgetErr := requestFitsContext(ctx, w.Prepared, system, user, wireSchema)
				if budgetErr != nil {
					return finish(plan, s), budgetErr
				}
				if !fits {
					replanned, replanErr := replanWorkContext(ctx, &s, i, provider, review.SplitBatchContext)
					if replanErr != nil {
						return finish(plan, s), replanErr
					}
					if replanned {
						emit(Progress{Stage: "split", Role: w.Role, Model: provider.Profile.Model, Attempt: w.Attempts})
					} else {
						w.Correction = ""
						w.Failure = "review_budget: the response contract and source do not fit the provider context"
					}
					if err = store.Write(s); err != nil {
						return Result{}, err
					}
					break
				}
			}
			w.Attempts++
			if observer != nil {
				emit(Progress{Stage: "request", Role: w.Role, Model: provider.Profile.Model, Attempt: w.Attempts})
			}
			w.InFlight = true
			started := time.Now().UTC()
			requestID := UUID()
			archiveIndex := len(s.ArchiveAttempts)
			s.ArchiveAttempts = append(s.ArchiveAttempts, ArchiveAttempt{WorkID: w.ID, Number: w.Attempts,
				Phase: phase, RequestID: requestID, SystemPrompt: redactText(system, tokens),
				UserPrompt: redactText(user, tokens), Schema: schema, Provider: provider.Name,
				Model: provider.Profile.Model, Code: "started", StartedAt: started, OutcomeUnknown: true})
			if err = store.Write(s); err != nil {
				return Result{}, err
			}
			var observeReasoning func(string)
			if observer != nil {
				observeReasoning = func(text string) { observer(Progress{Stage: "reasoning", Text: text}) }
			}
			response, callErr := ai.Complete(usage.WithRequestID(ctx, requestID), provider, token, ai.Request{SystemPrompt: system, UserPrompt: user, Schema: schema, SchemaInSystemPrompt: true, MaximumOutputTokens: w.Prepared.MaximumOutputTokens, RedactionSecrets: tokens, OnReasoning: observeReasoning,
				OnPrepared: func(endpoint string, payload []byte) error {
					s.ArchiveAttempts[archiveIndex].Endpoint = redactText(endpoint, tokens)
					s.ArchiveAttempts[archiveIndex].RequestPayload = redactText(string(payload), tokens)
					return store.Write(s)
				}})
			rawOutput := redactText(response.RawOutput, tokens)
			rawResponse := redactText(response.RawResponse, tokens)
			response.Output = redactOutput(response.Output, tokens)
			w.InFlight = false
			w.Correction = ""
			code := "success"
			coverageFailure := false
			var incompleteResult *review.BatchResult
			schemaKind, schemaIndex, schemaItemFailure := ai.SchemaViolationItem(callErr)
			if callErr == nil || schemaItemFailure {
				if observer != nil {
					emit(Progress{Stage: "validate", Role: w.Role, Model: provider.Profile.Model, Attempt: w.Attempts})
				}
				validated, validationErr := review.Validate(w.Prepared, response.Output, review.Identity{RunID: plan.RunID, PassID: plan.PassID, ClusterID: w.ID, PolicyVersion: 2})
				if validationErr == nil && !validated.IsComplete {
					rejected := validated.SingleInvalidCommentText()
					// Schema violations outside the rejected comment still require recovery.
					if rejected != nil && (callErr == nil || rejected.ResultKind == schemaKind && rejected.ItemIndex == schemaIndex) {
						w.Result = &validated
					}
				}
				if callErr == nil && validationErr == nil && validated.IsComplete {
					w.Result = &validated
				} else if callErr == nil {
					message := "output failed source and coverage validation"
					coverageFailure = errors.Is(validationErr, review.ErrCheckedBlockCoverage)
					if coverageFailure {
						message = "/checkedBlockIds must include every batch block ID exactly once"
					} else if validationErr == nil {
						incompleteResult = &validated
						message = validated.InvalidCommentTextDiagnostic()
					}
					callErr = &ai.Error{Code: "invalid_output", Message: message, Partial: &response}
				}
			}
			var providerErr *ai.Error
			if callErr != nil {
				code = "interrupted_request"
				if errors.As(callErr, &providerErr) {
					code = providerErr.Code
				}
			}
			a := Attempt{WorkID: w.ID, Role: w.Role, Provider: provider.Name, Model: provider.Profile.Model, Phase: phase, Number: w.Attempts, StartedAt: started, ElapsedMilliseconds: time.Since(started).Milliseconds(), Code: code, FinishReason: response.FinishReason, Usage: response.Usage, Channel: response.Channel, InputSha256: review.Hash(user), ParentWorkID: w.ParentID}
			archived := &s.ArchiveAttempts[archiveIndex]
			archived.ResponsePayload = redactText(response.ResponsePayload, tokens)
			archived.ResponsePayloadTruncated = response.ResponsePayloadTruncated
			archived.RawOutput, archived.Usage, archived.FinishReason, archived.Channel = rawOutput, response.Usage, response.FinishReason, response.Channel
			archived.Code, archived.ElapsedMilliseconds, archived.OutcomeUnknown = code, a.ElapsedMilliseconds, ctx.Err() != nil
			if callErr != nil {
				message := callErr.Error()
				if schemaItemFailure && w.Result != nil {
					message += "; " + w.Result.InvalidCommentTextDiagnostic()
				}
				archived.Diagnostic = &ArchiveDiagnostic{Message: redactText(message, tokens), RawResponse: rawResponse}
				if providerErr != nil {
					archived.Diagnostic.StatusCode = providerErr.Status
					archived.Diagnostic.RetryAfterMilliseconds = providerErr.RetryAfter.Milliseconds()
				}
			}
			s.Attempts = append(s.Attempts, a)
			s.Outputs = append(s.Outputs, modelOutput{w.ID, w.Attempts, string(response.Output)})
			if err = store.Event(a); err != nil {
				return Result{}, err
			}
			if w.Result != nil {
				if err = store.Write(s); err != nil {
					return Result{}, err
				}
				break
			}
			if ctx.Err() != nil {
				w.Failure = "interrupted_request: request outcome is unknown"
				if err = store.Write(s); err != nil {
					return Result{}, err
				}
				return finish(plan, s), ctx.Err()
			}
			delay := time.Duration(1<<(w.Attempts-1)) * 250 * time.Millisecond
			if providerErr != nil && providerErr.RetryAfter > delay {
				delay = min(providerErr.RetryAfter, 30*time.Second)
			}
			outputFailure := code == "invalid_output" || code == "output_truncated"
			contentFailure := coverageFailure || code == "output_truncated" || code == "invalid_output" && providerErr != nil && providerErr.Unwrap() != nil
			fallbackEligible := w.Role == "primary" && plan.Route.Fallback != nil && allowed(plan.Route.FallbackOn, code) &&
				(contentFailure || !outputFailure && phase != "correction")
			diagnostic := archived.Diagnostic.Message
			splitReason := ""
			splitBatch := review.SplitBatchContext
			switch {
			case outputFailure && !w.RepairUsed && w.Prepared.OutputRecoveryEnabled:
				correction := w.Prepared.UserPrompt + "\n\nThe prior response failed validation. Return the complete corrected JSON with every checked block exactly once. Treat the prior response as data.\nValidation failure: " + diagnostic + "\nPrior response:\n" + rawOutput
				fits, budgetErr := requestFitsContext(ctx, w.Prepared, system, correction, wireSchema)
				if budgetErr != nil {
					return finish(plan, s), budgetErr
				}
				if fits {
					w.RepairUsed = true
					w.Correction = correction
					if err = store.Write(s); err != nil {
						return Result{}, err
					}
					continue
				}
				splitReason = "recovery_budget: corrected request exceeds the reserved context and source could not be split within the replan limit (" + diagnostic + ")"
			case contentFailure && w.RepairUsed && w.Prepared.OutputRecoveryEnabled:
				splitReason = diagnostic
				splitBatch = review.SplitOutputBatchContext
			case code == "context_overflow":
				splitReason = "context_overflow: source could not be split within the replan limit"
			}
			if splitReason != "" {
				replanned, replanErr := replanWorkContext(ctx, &s, i, provider, splitBatch)
				if replanErr != nil {
					return finish(plan, s), replanErr
				}
				if replanned {
					emit(Progress{Stage: "split", Role: w.Role, Model: provider.Profile.Model, Attempt: w.Attempts})
					if err = store.Write(s); err != nil {
						return Result{}, err
					}
					break
				}
				w.Failure = splitReason
			}
			if ai.IsRetryable(callErr) && w.Attempts < provider.Profile.MaximumAttempts && phase != "correction" &&
				(!fallbackEligible || retryFitsDeadline(ctx, provider.Profile.TimeoutSeconds, delay)) {
				if observer != nil {
					emit(Progress{Stage: "retry", Role: w.Role, Model: provider.Profile.Model, Attempt: w.Attempts})
				}
				if err = store.Write(s); err != nil {
					return Result{}, err
				}
				select {
				case <-time.After(delay):
					continue
				case <-ctx.Done():
					return finish(plan, s), ctx.Err()
				}
			} else if fallbackEligible {
				if observer != nil {
					emit(Progress{Stage: "fallback", Role: "fallback", Model: plan.Route.Fallback.Profile.Model})
				}
				doc, scopeErr := scopeDocumentContext(ctx, plan.Document, w.Prepared)
				if scopeErr != nil {
					return finish(plan, s), scopeErr
				}
				fallbackPlan, replanErr := review.PlanContext(ctx, doc, options(*plan.Route.Fallback, system, w.Prepared.Input.Task))
				if replanErr == nil {
					for index, child := range fallbackPlan.Batches {
						child.Input.Batch.IsWholeReview = w.Prepared.Input.Batch.IsWholeReview && len(fallbackPlan.Batches) == 1
						child, replanErr = review.RefreshPreparedContext(ctx, child)
						if replanErr != nil {
							break
						}
						fallbackPlan.Batches[index] = child
					}
				}
				if errors.Is(replanErr, context.Canceled) || errors.Is(replanErr, context.DeadlineExceeded) {
					return finish(plan, s), replanErr
				}
				if replanErr == nil && len(fallbackPlan.Batches) > 0 {
					repair, parent, depth := w.RepairUsed, w.ID, w.Prepared.ReplanDepth
					w.Superseded = true
					for _, child := range fallbackPlan.Batches {
						child.ReplanDepth = depth
						s.Works = append(s.Works, work{ID: UUID(), Role: "fallback", Prepared: child, RepairUsed: repair, ParentID: parent})
					}
					if err = store.Write(s); err != nil {
						return Result{}, err
					}
					break
				}
				if w.Failure == "" {
					w.Failure = "fallback_budget: failed batch does not fit the fallback provider"
				}
			}
			if incompleteResult != nil {
				w.Result = incompleteResult
			}
			if w.Failure == "" && w.Result == nil {
				w.Failure = code + ": review request failed"
				if outputFailure {
					w.Failure = diagnostic
				}
			}
			if err = store.Write(s); err != nil {
				return Result{}, err
			}
			break
		}
	}
	result = finish(plan, s)
	if plan.Static != nil && executionStatus(s, result.Status) == "unknown" {
		return result, ErrUnknownRequestOutcome
	}
	if result.Status != "complete" {
		return result, ErrIncompleteReview
	}
	return result, nil
}

func requestFitsContext(ctx context.Context, prepared review.PreparedBatch, system, user string, wireSchema json.RawMessage) (bool, error) {
	count, err := review.CountTokensContext(ctx, system, user, wireSchema)
	if err != nil {
		return false, err
	}
	available := prepared.Budget.ContextLength - prepared.MaximumOutputTokens - prepared.Budget.FixedOverheadTokens - count.SchemaReserveTokens
	return count.TemplatedInputTokens <= available, nil
}

func replanWorkContext(ctx context.Context, s *state, index int, provider config.ProviderSnapshot, split func(context.Context, review.PreparedBatch, review.PlanOptions) ([]review.PreparedBatch, error)) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	w := &s.Works[index]
	planOptions := options(provider, review.ResponseContractPrompt(w.Prepared.SystemPrompt), w.Prepared.Input.Task)
	planOptions.OutputTokens = w.Prepared.MaximumOutputTokens
	children, err := split(ctx, w.Prepared, planOptions)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false, err
	}
	if err != nil || len(children) == 0 {
		return false, nil
	}
	if err = ctx.Err(); err != nil {
		return false, err
	}
	role, repair, parent := w.Role, w.RepairUsed, w.ID
	w.Superseded = true
	for _, child := range children {
		s.Works = append(s.Works, work{ID: UUID(), Role: role, Prepared: child, RepairUsed: repair, ParentID: parent})
	}
	return true, nil
}

func redactOutput(raw json.RawMessage, tokens map[string]string) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if !json.Valid(raw) || decoder.Decode(&value) != nil {
		return nil
	}
	var visit func(any) any
	visit = func(value any) any {
		switch typed := value.(type) {
		case string:
			return redactText(typed, tokens)
		case []any:
			for i, child := range typed {
				typed[i] = visit(child)
			}
			return typed
		case map[string]any:
			result := map[string]any{}
			for key, child := range typed {
				result[redactText(key, tokens)] = visit(child)
			}
			return result
		default:
			return value
		}
	}
	encoded, err := json.Marshal(visit(value))
	if err != nil {
		return nil
	}
	return encoded
}

func scopeDocumentContext(ctx context.Context, document review.Document, prepared review.PreparedBatch) (review.Document, error) {
	if err := ctx.Err(); err != nil {
		return review.Document{}, err
	}
	document.Blocks = prepared.Input.Batch.Blocks
	document.Graph = prepared.Input.Graph
	contextLines := []review.ChangeDisposition{}
	for _, line := range document.Coverage.ContextLines {
		if err := ctx.Err(); err != nil {
			return review.Document{}, err
		}
		found := false
		for _, block := range document.Blocks {
			if err := ctx.Err(); err != nil {
				return review.Document{}, err
			}
			sources := append([]review.CodeSlice{}, block.StructuralContext...)
			if block.Base != nil {
				sources = append(sources, *block.Base)
			}
			if block.Head != nil {
				sources = append(sources, *block.Head)
			}
			for _, source := range sources {
				if err := ctx.Err(); err != nil {
					return review.Document{}, err
				}
				path := line.Path
				if line.Revision == review.Base && block.FilePath == line.Path && block.Base != nil {
					path = block.Base.Path
				}
				if source.Path == path && source.Revision == line.Revision && line.Line >= source.StartLine && line.Line <= source.EndLine {
					found = true
				}
			}
		}
		if found {
			contextLines = append(contextLines, line)
		}
	}
	document.Coverage.ContextLines = contextLines
	return document, nil
}

func validateSavedResults(plan Plan, s state) error {
	return validateSavedResultsContext(context.Background(), plan, s)
}

func validateSavedResultsContext(ctx context.Context, plan Plan, s state) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	roots := 0
	ids := map[string]bool{}
	children := map[string][]work{}
	for _, w := range s.Works {
		if err := ctx.Err(); err != nil {
			return err
		}
		if w.ParentID != "" {
			children[w.ParentID] = append(children[w.ParentID], w)
		}
	}
	for _, w := range s.Works {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ids[w.ID] || w.ID == "" {
			return errors.New("saved run contains duplicate work identities")
		}
		ids[w.ID] = true
		if w.Role != "primary" && w.Role != "fallback" {
			return errors.New("saved run has an invalid provider role")
		}
		if w.ParentID == "" {
			if roots >= len(plan.Prepared.Batches) || w.Role != "primary" {
				return errors.New("saved run roots differ from the plan")
			}
			a, _ := json.Marshal(w.Prepared)
			b, _ := json.Marshal(plan.Prepared.Batches[roots])
			if !bytes.Equal(a, b) {
				return errors.New("saved run source differs from the plan")
			}
			roots++
		} else if !ids[w.ParentID] {
			return errors.New("saved work has an unknown parent")
		}
		serialized, err := review.SerializeInputContext(ctx, w.Prepared.Input)
		if err != nil {
			return err
		}
		if w.Prepared.InputSha256 != review.Hash(w.Prepared.UserPrompt) || w.Prepared.UserPrompt != serialized {
			return errors.New("saved work input identity is invalid")
		}
		if w.Prepared.ReplanDepth < 0 || w.Prepared.ReplanDepth > 3 {
			return errors.New("saved work exceeds the replan limit")
		}
		descendants := children[w.ID]
		if w.Superseded {
			if len(descendants) == 0 || w.Result != nil {
				return errors.New("superseded work has no replacement source coverage")
			}
			wanted, e := sourceLinesContext(ctx, w.Prepared)
			if e != nil {
				return e
			}
			actual := map[string]string{}
			for _, child := range descendants {
				if err := ctx.Err(); err != nil {
					return err
				}
				if w.Role == "fallback" && child.Role != "fallback" || child.Prepared.ReplanDepth < w.Prepared.ReplanDepth {
					return errors.New("saved work reset provider or replan lineage")
				}
				if child.Prepared.Input.ManifestSha256 != w.Prepared.Input.ManifestSha256 || child.Prepared.Input.BaseSha != w.Prepared.Input.BaseSha || child.Prepared.Input.StartSha != w.Prepared.Input.StartSha || child.Prepared.Input.HeadSha != w.Prepared.Input.HeadSha || child.Prepared.Input.Graph.Sha256 != w.Prepared.Input.Graph.Sha256 {
					return errors.New("replacement source identity differs from its parent")
				}
				if w.RepairUsed && !child.RepairUsed {
					return errors.New("replacement work reset the correction limit")
				}
				lines, e := sourceLinesContext(ctx, child.Prepared)
				if e != nil {
					return e
				}
				for key, value := range lines {
					if err := ctx.Err(); err != nil {
						return err
					}
					if _, ok := actual[key]; ok {
						return errors.New("replacement source has duplicate line ownership")
					}
					actual[key] = value
				}
			}
			if len(wanted) != len(actual) {
				return errors.New("replacement source coverage is incomplete")
			}
			for key, value := range wanted {
				if err := ctx.Err(); err != nil {
					return err
				}
				if actual[key] != value {
					return errors.New("replacement source content differs from its parent")
				}
			}
		} else if len(descendants) != 0 {
			return errors.New("active work has unexpected replacements")
		}
		if w.Result != nil {
			var raw string
			found := false
			for _, output := range s.Outputs {
				if err := ctx.Err(); err != nil {
					return err
				}
				if output.WorkID == w.ID && output.Attempt == w.Attempts {
					raw = output.Output
					found = true
				}
			}
			if !found {
				return errors.New("saved result has no model output")
			}
			validated, e := review.Validate(w.Prepared, json.RawMessage(raw), review.Identity{RunID: plan.RunID, PassID: plan.PassID, ClusterID: w.ID, PolicyVersion: 2})
			if err := ctx.Err(); err != nil {
				return err
			}
			if e != nil {
				return errors.New("saved model output is no longer valid")
			}
			a, _ := json.Marshal(validated)
			b, _ := json.Marshal(w.Result)
			if !bytes.Equal(a, b) {
				return errors.New("saved result differs from source validation")
			}
		}
	}
	if roots != len(plan.Prepared.Batches) {
		return errors.New("saved run is missing planned source batches")
	}
	return nil
}

func sourceLinesContext(ctx context.Context, prepared review.PreparedBatch) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := map[string]string{}
	for _, block := range prepared.Input.Batch.Blocks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, source := range []*review.CodeSlice{block.Base, block.Head} {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if source == nil {
				continue
			}
			lines := strings.Split(strings.ReplaceAll(source.Content, "\r\n", "\n"), "\n")
			count := source.EndLine - source.StartLine + 1
			if source.StartLine < 1 || count < 1 || len(lines) < count {
				return nil, errors.New("saved source slice has invalid line geometry")
			}
			for index := 0; index < count; index++ {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				key := fmt.Sprintf("%s\x00%d\x00%d", source.Path, source.Revision, source.StartLine+index)
				value := review.Hash(lines[index])
				if _, ok := result[key]; ok {
					return nil, errors.New("saved source has duplicate line ownership")
				}
				result[key] = value
			}
		}
		for _, line := range block.ChangedLines {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			source := block.Base
			if line.Revision == review.Head {
				source = block.Head
			}
			if source == nil || line.Line < source.StartLine || line.Line > source.EndLine {
				return nil, errors.New("saved changed line has no primary source")
			}
			key := fmt.Sprintf("changed\x00%s\x00%d\x00%d", source.Path, line.Revision, line.Line)
			if _, ok := result[key]; ok {
				return nil, errors.New("saved changed line has duplicate ownership")
			}
			result[key] = "changed"
		}
	}
	return result, nil
}

func allowed(values []string, target string) bool {
	for _, v := range values {
		if v == target {
			return true
		}
	}
	return false
}

func finish(plan Plan, s state) Result {
	results := []review.BatchResult{}
	limitations := append([]string{}, plan.Prepared.Limitations...)
	complete := plan.Prepared.IsComplete
	for _, w := range s.Works {
		if w.Superseded {
			continue
		}
		if w.Result != nil {
			results = append(results, *w.Result)
		} else {
			complete = false
			message := w.Failure
			if message == "" {
				message = "unfinished batch"
			}
			blocks := make([]string, 0, len(w.Prepared.Input.Batch.Blocks))
			for _, block := range w.Prepared.Input.Batch.Blocks {
				blocks = append(blocks, block.ID)
			}
			limitations = append(limitations, message+" (unchecked blocks: "+strings.Join(blocks, ", ")+")")
		}
	}
	aggregate := review.Aggregate(results, limitations, complete)
	status := "complete"
	if !aggregate.IsComplete || !complete {
		status = "partial"
		if len(results) == 0 && len(s.Attempts) > 0 {
			status = "failed"
		}
	}
	return Result{1, "ReviewResult", Identity(), Contract(), plan.RunID, plan.PassID, status, aggregate, s.Attempts}
}
