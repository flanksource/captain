package cli

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/flanksource/captain/pkg/api"
)

// setModel switches the live run to another of its provider's models and keeps
// it for every later follow-up turn.
func (c *chatSession) setModel(ctx context.Context, name string) (ChatModelResponse, error) {
	if strings.TrimSpace(name) == "" {
		return ChatModelResponse{}, newChatError(http.StatusBadRequest, "model is required")
	}
	c.mu.Lock()
	terminal, status, provider := c.terminal, c.state.Status, c.provider
	switchable, model := c.state.Capabilities.SetModel, c.modelLocked()
	c.mu.Unlock()
	switch {
	case terminal:
		return ChatModelResponse{}, newChatError(http.StatusConflict, "run is terminal")
	case !switchable:
		return ChatModelResponse{}, c.cannotSwitch(api.ToolSetModel, "model")
	case provider == nil || (status != "idle" && status != "running"):
		return ChatModelResponse{}, newChatError(http.StatusConflict, "run is not ready for a model change")
	}
	runtime := provider.GetRuntime()
	owner := providerOf(runtime)
	model.Name, model.ID, model.Mode, model.Provider, model.Fallbacks = strings.TrimSpace(name), "", runtime.Mode, nil, nil
	resolved, err := api.ResolveModel(model)
	if err != nil {
		return ChatModelResponse{}, newChatError(http.StatusUnprocessableEntity, err.Error())
	}
	if resolved.Provider != owner || resolved.Mode != runtime.Mode {
		return ChatModelResponse{}, newChatError(http.StatusUnprocessableEntity,
			fmt.Sprintf("model %q does not run on %s, which this run cannot leave", name, runtime))
	}
	switcher, ok := api.ProviderAs[api.ModelSwitchableProvider](provider)
	if !ok {
		return ChatModelResponse{}, fmt.Errorf("runtime %s declares a model switch its provider does not implement", runtime)
	}
	if err := switcher.SetModel(ctx, resolved.Name); err != nil {
		return ChatModelResponse{}, err
	}
	c.mu.Lock()
	c.model = &resolved
	c.state.Model = resolved.Name
	state := c.stateCopyLocked()
	c.mu.Unlock()
	c.stream.setChatState(state)
	return ChatModelResponse{RunID: c.runID, Model: resolved.Name}, nil
}

// modelLocked is the model follow-up turns run on: the rendered one until a
// switch replaces it.
func (c *chatSession) modelLocked() api.Model {
	if c.model != nil {
		return *c.model
	}
	return c.rendered.Input.Model
}

// cannotSwitch says why the person has no such control on this run.
func (c *chatSession) cannotSwitch(control, what string) error {
	owner, _ := api.ProviderByName(c.rendered.Provider)
	if !c.rendered.Input.Permissions.Tools.AllowsPersonControl(owner, control) {
		return newChatError(http.StatusForbidden, fmt.Sprintf("this run's tool permissions deny %s, so its %s cannot be changed", control, what))
	}
	return newChatError(http.StatusConflict, "active runtime cannot switch "+what)
}
