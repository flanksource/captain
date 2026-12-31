package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	promptlib "github.com/flanksource/captain/pkg/ai/prompt"
	"github.com/flanksource/captain/pkg/api"
)

// PromptUIDefaults is what the run page's choices resolve to: the values a run
// would use for everything the page leaves unset.
type PromptUIDefaults struct {
	Resolution api.ResolvedSpec `json:"resolution"`
	// MissingModel is set when the run needs a model and nothing names one.
	MissingModel bool `json:"missingModel,omitempty"`
	// VerifyOnly is set when the prompt only runs its checks, so no agent has
	// to be available.
	VerifyOnly bool `json:"verifyOnly,omitempty"`
	// CannotAsk is why the agent could not ask the person questions.
	CannotAsk string `json:"cannotAsk,omitempty"`
}

// handlePromptUIDefaults resolves the prompt named by ?prompt= (none is a
// one-off prompt) and the presets and spec in the body against the
// configuration as it is now.
func handlePromptUIDefaults(dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request PromptRenderRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "read the run's choices: "+err.Error(), http.StatusBadRequest)
			return
		}
		defaults, err := promptUIDefaults(r.Context(), r.URL.Query().Get("prompt"), request, dir)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeServeJSON(w, http.StatusOK, defaults)
	}
}

// listedPromptRecord finds a prompt by the id it is listed under. Unlike
// resolvePromptRecord it takes no path, which a request must not choose.
func listedPromptRecord(ctx context.Context, id string) (promptRecord, error) {
	records, err := listPromptRecords(ctx)
	if err != nil {
		return promptRecord{}, err
	}
	for _, record := range records {
		if record.ID == id {
			return record, nil
		}
	}
	return promptRecord{}, fmt.Errorf("prompt %q not found", id)
}

// promptUIDefaults layers the choices as a render does, but renders the
// template without variables and never runs its input hooks.
func promptUIDefaults(ctx context.Context, id string, request PromptRenderRequest, dir string) (PromptUIDefaults, error) {
	saved, err := loadSavedConfig()
	if err != nil {
		return PromptUIDefaults{}, err
	}
	record, content := draftPromptRecord(), ephemeralPromptContent()
	if strings.TrimSpace(id) != "" {
		if record, err = listedPromptRecord(ctx, strings.TrimSpace(id)); err != nil {
			return PromptUIDefaults{}, err
		}
		if content, err = readPromptContent(record); err != nil {
			return PromptUIDefaults{}, err
		}
	}
	base, err := selectPromptBase(ctx, content, request, saved)
	if err != nil {
		return PromptUIDefaults{}, err
	}
	frontmatter, _, err := promptlib.Load(content).Render(promptlib.RenderOptions{Data: map[string]any{}, Declared: true, Dir: promptDir(record)})
	if err != nil {
		return PromptUIDefaults{}, fmt.Errorf("read prompt %s: %w", record.Rel, err)
	}
	// Judged before the text is dropped: a prompt with none may only verify.
	verifyOnly := frontmatter.IsVerifyOnly() && len(frontmatter.Workflow.Verify.Prompts) == 0
	frontmatter.Prompt = api.Prompt{}
	layers, err := promptLayers(base.Layers, record.Rel, frontmatter, request.Spec)
	if err != nil {
		return PromptUIDefaults{}, err
	}
	resolved, err := AIRuntimeOptions{}.resolveAuthored(AIRuntimeResolveOptions{Layers: layers, Saved: saved, Cwd: dir})
	if err != nil {
		return PromptUIDefaults{}, err
	}
	spec := resolved.Resolution.Spec
	out := PromptUIDefaults{Resolution: resolved.Resolution, MissingModel: spec.Name == "" && !verifyOnly, VerifyOnly: verifyOnly}
	if !verifyOnly && spec.Provider != nil {
		out.CannotAsk = questionsUnavailable(api.RuntimeOf(spec.Provider, spec.Mode), spec)
	}
	return out, nil
}
