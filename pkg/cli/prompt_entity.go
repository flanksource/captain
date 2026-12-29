package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/flanksource/captain/pkg/ai"
	promptlib "github.com/flanksource/captain/pkg/ai/prompt"
	"github.com/flanksource/captain/pkg/aichat"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/flanksource/clicky"
	clickyapi "github.com/flanksource/clicky/api"
	clickyrpc "github.com/flanksource/clicky/rpc"
)

type promptSourcesContextKey struct{}

var registerPromptEntityOnce sync.Once

type PromptListOptions struct {
	Query  string `flag:"query" help:"Search prompt name, description, model, or path"`
	Source string `flag:"source" help:"Filter by source: all|embedded|local|executed|<source-id>"`
}

type PromptVariable struct {
	Name        string `json:"name"`
	Type        string `json:"type,omitempty"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

type PromptSummary struct {
	Origin      string   `json:"origin,omitempty"`
	RunID       string   `json:"runId,omitempty"`
	SessionID   string   `json:"sessionId,omitempty"`
	QueuedAt    string   `json:"queuedAt,omitempty"`
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	SourceKind  string   `json:"sourceKind"`
	SourceID    string   `json:"sourceId"`
	Source      string   `json:"source"`
	Path        string   `json:"path"`
	RelPath     string   `json:"relPath"`
	Writable    bool     `json:"writable"`
	Model       string   `json:"model,omitempty"`
	Mode        string   `json:"mode,omitempty"`
	Presets     []string `json:"presets,omitempty"`
	// RuntimeProfile is the profile (id or name) the frontmatter pins, if any.
	RuntimeProfile string                 `json:"runtimeProfile,omitempty"`
	Runtimes       []api.Model            `json:"runtimes,omitempty"`
	Variables      []PromptVariable       `json:"variables,omitempty"`
	ParseError     string                 `json:"parseError,omitempty"`
	Diagnostics    []promptlib.Diagnostic `json:"diagnostics,omitempty"`
	UpdatedAt      string                 `json:"updatedAt,omitempty"`
	// Version identifies the exact content this summary describes; writes echo
	// it back as baseVersion so a concurrent edit is reported, not clobbered.
	Version string `json:"version,omitempty"`
}

func (p PromptSummary) GetID() string          { return p.ID }
func (p PromptSummary) GetName() string        { return p.Name }
func (p PromptSummary) GetDescription() string { return p.Description }

func (p PromptSummary) Columns() []clickyapi.ColumnDef {
	return []clickyapi.ColumnDef{
		clickyapi.Column("name").Label("Name").Build(),
		clickyapi.Column("source").Label("Source").Build(),
		clickyapi.Column("relPath").Label("Path").MaxWidth(54).Build(),
		clickyapi.Column("model").Label("Model").Build(),
		clickyapi.Column("description").Label("Description").MaxWidth(80).Build(),
		clickyapi.Column("validation").Label("Validation").MaxWidth(80).Build(),
	}
}

func (p PromptSummary) Row() map[string]any {
	return map[string]any{
		"name":        p.Name,
		"source":      p.Source,
		"relPath":     p.RelPath,
		"model":       p.Model,
		"description": p.Description,
		"validation":  p.RowDetail(),
	}
}

type PromptDetail struct {
	PromptSummary
	Content          string              `json:"content"`
	InputSchemaType  api.SchemaType      `json:"inputSchemaType,omitempty"`
	InputSchema      map[string]any      `json:"inputSchema,omitempty"`
	InputDefault     map[string]any      `json:"inputDefault,omitempty"`
	OutputSchemaType api.SchemaType      `json:"outputSchemaType,omitempty"`
	OutputSchema     map[string]any      `json:"outputSchema,omitempty"`
	Metadata         map[string]any      `json:"metadata,omitempty"`
	Run              PromptRenderRequest `json:"run"`
}

type PromptWriteRequest struct {
	Target  string `json:"target"`
	RelPath string `json:"relPath"`
	Name    string `json:"name"`
	Content string `json:"content"`
	// BaseVersion is the PromptSummary.Version the editor loaded; an update whose
	// base no longer matches the file is refused as a conflict.
	BaseVersion string `json:"baseVersion,omitempty"`
}

type PromptRenderRequest struct {
	Directory string         `json:"-"`
	Variables map[string]any `json:"variables,omitempty"`
	// Presets selects ordered reusable task specs. A present empty list clears
	// a frontmatter selection.
	Presets []string `json:"presets,omitempty"`
	// RuntimeProfile selects the catalog profile (id or name) whose presets and
	// spec were layered beneath the frontmatter. It is deprecated and ignored.
	RuntimeProfile string      `json:"runtimeProfile,omitempty"`
	Spec           *api.Spec   `json:"spec,omitempty"`
	Runtimes       []api.Model `json:"runtimes,omitempty"`
	Chat           bool        `json:"chat,omitempty"`
	// Content, when set, is an unsaved draft rendered in place of the saved file;
	// without a prompt id it is a self-contained prompt, frontmatter included.
	Content string `json:"content,omitempty"`
	// Literal marks Content as caller data rather than an authored template, so
	// the frontmatter split is skipped. CLI-only: an HTTP caller always names a
	// saved prompt or posts a draft that is one.
	Literal bool `json:"-"`
}

type PromptRenderResult struct {
	ID               string         `json:"id"`
	Name             string         `json:"name"`
	Model            string         `json:"model,omitempty"`
	Provider         string         `json:"provider,omitempty"`
	Mode             string         `json:"mode,omitempty"`
	User             string         `json:"user,omitempty"`
	System           string         `json:"system,omitempty"`
	Input            ai.Request     `json:"input"`
	Config           ai.Config      `json:"config"`
	InputSchema      map[string]any `json:"inputSchema,omitempty"`
	InputSchemaType  api.SchemaType `json:"inputSchemaType,omitempty"`
	InputDefault     map[string]any `json:"inputDefault,omitempty"`
	OutputSchema     map[string]any `json:"outputSchema,omitempty"`
	OutputSchemaType api.SchemaType `json:"outputSchemaType,omitempty"`
	Runtimes         []api.Model    `json:"runtimes,omitempty"`
	variants         []AIRuntimeResolved
	FanOut           *promptlib.FanOut `json:"fanout,omitempty"`
	fanOutSource     *promptFanOutSource
	// catalogs are the host tool catalogs the render's request provides, scoped
	// to its values, for the run to bind the spec's mcp selection from.
	catalogs map[string]api.ToolProvider
	// resumeFallback renders the run that replaces this one when the session it
	// resumes cannot be; replacesResume marks that run.
	resumeFallback func() (PromptRenderResult, error)
	replacesResume bool
	// Resolution is the layer trace the render resolved through; its Spec is
	// the final request after saved defaults, so the trace explains Input.
	Resolution      api.ResolvedSpec `json:"resolution"`
	ValidationError string           `json:"validationError,omitempty"`
	// Skip is set when an input hook asked not to run the prompt; a run reports
	// it as status skipped without calling a model.
	Skip *promptrun.Skip `json:"skip,omitempty"`
}

// PromptActionFlags is the full flag surface for `captain prompt run|render` —
// the same knobs as `captain ai prompt` (AIRuntimeOptions) plus the prompt-body
// fields — so the two commands are one. The positional (a discovered name,
// .prompt filepath, or registry id) is the prompt source; --prompt/-p and stdin
// are alternatives.
type PromptActionFlags struct {
	MCPCatalog string `flag:"mcp-catalog" category:"Model runtime" help:"Bind a registered stdio MCP server as a catalog for a local prompt run"`
	AIRuntimeOptions

	Prompt         string   `flag:"prompt" clicky:"cli-file-read" help:"Prompt text, @file or @url to load it, or - for stdin; alternative to the positional" short:"p"`
	Preset         []string `flag:"preset" help:"Runtime preset (id or name) layered beneath the prompt frontmatter (repeatable)" category:"Model runtime"`
	NoPresets      bool     `flag:"no-presets" help:"Clear presets selected by prompt frontmatter" category:"Model runtime"`
	RuntimeProfile string   `flag:"runtime-profile" help:"Deprecated and ignored; use --preset" category:"Model runtime"`
	System         string   `flag:"system" clicky:"cli-file-read" help:"System prompt (or @file/@url)" short:"s"`
	AppendSystem   string   `flag:"append-system" clicky:"cli-file-read" help:"Append text to the default system prompt (or @file/@url)"`
	Var            []string `flag:"var" split:"false" help:"Template variable (repeatable): key=value (@file loads it, - reads stdin), key:=json, key[]=@file or key[]=- for a list of lines" short:"V"`
	Attach         []string `flag:"attach" help:"Attach a local path or URL (repeatable; RFC 4180 comma-separated values allowed)" short:"A"`
	Vars           string   `flag:"vars" clicky:"cli-file-read" help:"JSON object of template variables (or @file.json)"`
	MultiModels    []string `flag:"multi-models" help:"Run prompt once per runtime selector in parallel, e.g. cli:sonnet-5,cmux:opus (repeatable; comma-separated allowed)" short:"M" category:"Model selection"`
	Timeout        string   `flag:"timeout" help:"Request timeout (default 120s; a relocating sandbox waits for the remote agent instead)" category:"Model runtime"`
	NoStream       bool     `flag:"no-stream" help:"Disable streaming; print only the final text (CLI)" category:"Model runtime"`
	Batch          int      `flag:"batch" help:"Split the input files (positional files after the prompt, plus --attach) into runs of N files each (spec batch.size)" category:"Model runtime"`
	BatchConc      int      `flag:"batch-concurrency" help:"How many batched runs execute at once (spec batch.concurrency, default 1)" category:"Model runtime"`
}

func (PromptActionFlags) ClickyActionFlags() {}

type promptSource struct {
	Kind     string
	ID       string
	Label    string
	Root     string
	WalkRoot string
	FS       fs.FS
	Writable bool
	Implicit bool
}

type promptRecord struct {
	Source    promptSource
	ID        string
	Path      string
	Rel       string
	UpdatedAt string
	ReadPath  string
	LinkError error
}

type promptRef struct {
	Kind     string
	SourceID string
	RelPath  string
}

type promptInspection struct {
	Metadata         map[string]any
	InputSchemaType  api.SchemaType
	InputSchema      map[string]any
	InputDefault     map[string]any
	OutputSchemaType api.SchemaType
	OutputSchema     map[string]any
	Runtimes         []api.Model
	Presets          []string
	RuntimeProfile   string
	Variables        []PromptVariable
}

func RegisterPromptEntity() {
	registerPromptEntityOnce.Do(func() {
		clicky.NewEntity[PromptSummary, PromptListOptions, PromptDetail]("prompt").
			Aliases("prompts").
			ToolGroup("captain.prompts").
			ListWithContext(listPrompts).
			GetWithContext(getPrompt).
			CreateWithContext(createPrompt).
			UpdateWithContext(updatePrompt).
			DeleteWithContext(deletePrompt).
			WithAction(clicky.WithActionFilters(clicky.ActionWithFlagsAndContext("render", PromptActionFlags{}, renderPromptAction).
				WithShort("Render a prompt (id, name, .prompt file, --prompt/-p, or stdin) without calling a model").
				WithOptionalID(), aiFilters[PromptActionFlags]())).
			WithAction(clicky.WithActionFlagSchema(clicky.WithActionFilters(clicky.ActionWithFlagsAndContext("run", PromptActionFlags{}, runPromptAction).
				WithShort("Run a prompt (id, name, .prompt file, --prompt/-p, or stdin)").
				WithOptionalID(), aiFilters[PromptActionFlags]()), "vars", promptVarsSchema)).
			WithAction(clicky.ActionWithFlagsAndContext("observe", PromptObserveFlags{}, observePromptAction).
				WithShort("Run exactly one runtime and emit a captain.observation/v1 JSON document").
				WithOptionalID()).
			Register()
	})
}

// PromptFS is a read-only prompt source a host embeds (typically an embed.FS,
// or an fs.Sub of one). Its .prompt files are listed under Label, resolve by
// bare name like any other source, and are never written.
type PromptFS struct {
	Label string
	FS    fs.FS
}

// PromptSources are the request-scoped prompt sources layered over captain's
// embedded examples and configured prompt dirs: writable local Dirs (resolved
// against the process cwd) and read-only host FS sources. Layers are the host's
// own spec defaults (api.HostSpecLayer) composed into every prompt render
// beneath the prompt and the request — the way a host supplies variables such as
// its own executable path. Catalogs are the tool catalogs the host runs
// in-process (a chat session's command tree), keyed by the name a prompt's mcp
// frontmatter selects them under; a run lists them with the values of the
// request that started it.
type PromptSources struct {
	Dirs     []string
	FS       []PromptFS
	Layers   []api.SpecLayer
	Catalogs map[string]aichat.ToolProvider
}

func (s PromptSources) empty() bool {
	return len(s.Dirs) == 0 && len(s.FS) == 0 && len(s.Layers) == 0 && len(s.Catalogs) == 0
}

// ContextWithPromptSources scopes prompt discovery and resolution under ctx to
// sources, so `prompt list|get|render|run` see them.
func ContextWithPromptSources(ctx context.Context, sources PromptSources) context.Context {
	return context.WithValue(ctx, promptSourcesContextKey{}, PromptSources{
		Dirs:     append([]string(nil), sources.Dirs...),
		FS:       append([]PromptFS(nil), sources.FS...),
		Layers:   append([]api.SpecLayer(nil), sources.Layers...),
		Catalogs: maps.Clone(sources.Catalogs),
	})
}

// PromptSourcesMiddleware applies ContextWithPromptSources to every request.
func PromptSourcesMiddleware(next http.Handler, sources PromptSources) http.Handler {
	if sources.empty() {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(ContextWithPromptSources(r.Context(), sources)))
	})
}

func listPrompts(ctx context.Context, opts PromptListOptions) ([]PromptSummary, error) {
	if opts.Source == "executed" {
		return executedPrompts(ctx, opts.Query)
	}
	records, err := listPromptRecords(ctx)
	if err != nil {
		return nil, err
	}
	filter := strings.ToLower(strings.TrimSpace(opts.Query))
	sourceFilter := strings.ToLower(strings.TrimSpace(opts.Source))
	var out []PromptSummary
	for _, record := range records {
		doc, err := loadPromptDocument(ctx, record)
		summary := doc.Summary
		if err != nil {
			return nil, err
		}
		if !promptSourceMatches(summary, sourceFilter) || !promptMatches(summary, filter) {
			continue
		}
		out = append(out, summary)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].SourceKind != out[j].SourceKind {
			return out[i].SourceKind < out[j].SourceKind
		}
		return out[i].RelPath < out[j].RelPath
	})
	return out, nil
}

func getPrompt(ctx context.Context, id string) (PromptDetail, error) {
	record, err := resolvePromptRecord(ctx, promptRecordOptions{ID: id})
	if err != nil {
		return PromptDetail{}, err
	}
	return promptDetail(ctx, record)
}

func createPrompt(ctx context.Context, body map[string]any) (PromptDetail, error) {
	var req PromptWriteRequest
	if err := decodePromptBody(ctx, body, &req); err != nil {
		return PromptDetail{}, err
	}
	return writeNewLocalPrompt(ctx, req)
}

func writeNewLocalPrompt(ctx context.Context, req PromptWriteRequest) (PromptDetail, error) {
	sources, err := buildPromptSources(ctx, promptSourceOptions{})
	if err != nil {
		return PromptDetail{}, err
	}
	source, ok := firstWritableSource(sources)
	if req.Target != "" {
		source, ok = writableSourceByID(sources, req.Target)
	}
	if !ok {
		return PromptDetail{}, fmt.Errorf("no writable prompt source configured")
	}
	rel, err := normalizeWriteRelPath(req.RelPath, req.Name)
	if err != nil {
		return PromptDetail{}, err
	}
	full, err := safeLocalPromptPath(source, rel)
	if err != nil {
		return PromptDetail{}, err
	}
	if strings.TrimSpace(req.Content) == "" {
		return PromptDetail{}, fmt.Errorf("prompt content cannot be empty")
	}
	record := promptRecord{Source: source, ID: encodePromptID(source.Kind, source.ID, rel), Path: full, Rel: rel}
	file, err := openLocalPromptFile(record, true)
	if err != nil {
		return PromptDetail{}, err
	}
	defer file.Close()
	if _, err := file.root.Stat(file.rel); err == nil {
		return PromptDetail{}, fmt.Errorf("prompt %s already exists", rel)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return PromptDetail{}, fmt.Errorf("stat %s: %w", full, err)
	}
	if _, err := parsedPromptDetail(record, req.Content); err != nil {
		return PromptDetail{}, invalidPromptError(err)
	}
	if err := file.root.MkdirAll(filepath.Dir(file.rel), 0o755); err != nil {
		return PromptDetail{}, fmt.Errorf("ensure prompt directory: %w", err)
	}
	if err := writePromptFileAtomic(file, req.Content); err != nil {
		return PromptDetail{}, err
	}
	return promptDetail(ctx, record)
}

func updatePrompt(ctx context.Context, id string, body map[string]any) (PromptDetail, error) {
	record, err := resolvePromptRecord(ctx, promptRecordOptions{ID: id})
	if err != nil {
		return PromptDetail{}, err
	}
	if !record.Source.Writable {
		return PromptDetail{}, fmt.Errorf("prompt source %q is read-only; use create to save a copy", record.Source.Label)
	}
	var req PromptWriteRequest
	if err := decodePromptBody(ctx, body, &req); err != nil {
		return PromptDetail{}, err
	}
	if strings.TrimSpace(req.Content) == "" {
		return PromptDetail{}, fmt.Errorf("prompt content cannot be empty")
	}
	_, err = safeLocalPromptPath(record.Source, record.Rel)
	if err != nil {
		return PromptDetail{}, err
	}
	if err := checkPromptBaseVersion(record, req.BaseVersion); err != nil {
		return PromptDetail{}, err
	}
	if _, err := parsedPromptDetail(record, req.Content); err != nil {
		return PromptDetail{}, invalidPromptError(err)
	}
	file, err := openLocalPromptFile(record, false)
	if err != nil {
		return PromptDetail{}, err
	}
	defer file.Close()
	if err := writePromptFileAtomic(file, req.Content); err != nil {
		return PromptDetail{}, err
	}
	record.UpdatedAt = ""
	return promptDetail(ctx, record)
}

func deletePrompt(ctx context.Context, id string) error {
	record, err := resolvePromptRecord(ctx, promptRecordOptions{ID: id})
	if err != nil {
		return err
	}
	if !record.Source.Writable {
		return fmt.Errorf("prompt source %q is read-only; use create to save a copy", record.Source.Label)
	}
	file, err := openLocalPromptFile(record, false)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := file.root.Remove(file.rel); err != nil {
		return fmt.Errorf("delete prompt: %w", err)
	}
	return nil
}

// renderPromptAction renders a prompt for `captain prompt render`. HTTP callers
// pass a structured api.Spec in the body (the request layer over the profile
// and frontmatter layers); the CLI passes explicit flags plus
// filepath/-p/stdin sources.
func renderPromptAction(ctx context.Context, id string, flags map[string]string) (PromptRenderResult, error) {
	rendered, err := renderPromptRequest(ctx, id, flags)
	if err != nil {
		return PromptRenderResult{}, err
	}
	if err := previewSchemaHooks(ctx, &rendered); err != nil {
		return PromptRenderResult{}, err
	}
	return rendered, nil
}

func renderPromptRequest(ctx context.Context, id string, flags map[string]string) (PromptRenderResult, error) {
	if _, isHTTP := clickyrpc.RequestFromContext(ctx); isHTTP {
		req, err := readRenderRequest(ctx, flags)
		if err != nil {
			return PromptRenderResult{}, err
		}
		return renderPrompt(ctx, id, req)
	}
	opts, err := actionFlagsToOptions(flags)
	if err != nil {
		return PromptRenderResult{}, err
	}
	opts.InputFiles = inputFilesFromContext(ctx)
	if err := validateInputFiles(opts.InputFiles); err != nil {
		return PromptRenderResult{}, err
	}
	stdin, err := readStdinIfCLI(ctx)
	if err != nil {
		return PromptRenderResult{}, err
	}
	return renderPromptCLI(ctx, id, opts, opts.Vars, stdin)
}
