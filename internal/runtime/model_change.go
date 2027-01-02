// model_change.go — volatile model switching for interactive main agents.
// Purpose: prepares provider clients locally, queues one tool-batch switch,
// and tracks the manual pair separately from a temporary active pair.
// Integration boundary: the model_change tool callback in, provider/compactor
// assignment at activation out; no config or session persistence.
// Layer: agent core. Dependencies: config, provider, tools (via callback wiring).
package runtime

import (
	"errors"
	"fmt"
	"strings"

	"github.com/mariusg0000/blazeai/internal/provider"
)

// ModelChangeHandler is an optional transport extension for applying a queued
// model switch under the transport's synchronization.
//
// WHAT:  Runs apply synchronously on the turn goroutine.
// WHY:   Console must update the visible model under its locks before the
// next LLM call; transports without it apply directly.
type ModelChangeHandler interface {
	ApplyModelChange(apply func())
}

// preparedModel is a validated provider client ready to activate.
//
// WHAT:  Carries the exact model ID and its effective reasoning level.
// HOW:   Preparation never touches the active provider, compactor, or baseline.
type preparedModel struct {
	modelID string
	level   string
	client  *provider.Client
}

// pendingModelChange is the one queued switch for a tool response batch.
type pendingModelChange struct {
	prepared  *preparedModel
	temporary bool
}

// prepareModel validates a pair and builds its client without activating it.
//
// WHAT:  Shares applyModel's validation, strict effort handling, and session binding.
// HOW:   The missing-catalog reload runs only when allowCatalogReload is set
//
//	(manual paths); tool validation and listing pass false and never reload.
func (a *Agent) prepareModel(modelID, level string, allowCatalogReload bool) (*preparedModel, error) {
	if err := validateModelInConfig(a.Config, modelID); err != nil {
		return nil, err
	}
	buildClients := func() (*provider.Client, error) {
		return provider.NewClient(a.Config, modelID)
	}
	client, err := buildClients()
	if err != nil {
		var missing *provider.ModelCatalogEntryMissingError
		if !allowCatalogReload || !errors.As(err, &missing) {
			return nil, fmt.Errorf("cannot create provider client: %w", err)
		}
		if err := a.Config.ReloadModelAdapters(); err != nil {
			return nil, err
		}
		client, err = buildClients()
		if err != nil {
			return nil, fmt.Errorf("cannot create provider client: %w", err)
		}
	}
	effectiveLevel := normalizeReasoningLevel(client.ReasoningLevels(), level)
	if level != "" && effectiveLevel != level {
		return nil, fmt.Errorf("reasoning level %q not supported by model %s", level, modelID)
	}
	client.ReasoningLevel = effectiveLevel
	if a.Session != nil {
		bindSessionIdentity(client, a.Session.Folder)
	}
	return &preparedModel{modelID: modelID, level: effectiveLevel, client: client}, nil
}

// activatePreparedModel installs a prepared client as the active pair.
//
// WHAT:  Assigns provider/compactor and resets baseline and pending compaction.
// HOW:   Entering temporary from non-temporary retains the manual pair;
//
//	a non-temporary activation clears the retained fields.
func (a *Agent) activatePreparedModel(prepared *preparedModel, temporary bool) {
	if temporary && !a.modelTemporary {
		a.manualModelID = a.ModelID
		a.manualReasoningLevel = a.ReasoningLevel
	}
	a.Provider = prepared.client
	a.ModelID = prepared.modelID
	a.ReasoningLevel = prepared.level
	// The baseline and pending request describe the previous client's responses.
	a.baseline = nil
	a.compactionRequested = false
	if a.Compactor != nil {
		a.Compactor.Provider = prepared.client
	}
	a.modelTemporary = temporary
	if !temporary {
		a.manualModelID = ""
		a.manualReasoningLevel = ""
	}
}

// manualPair returns the pair worker inheritance and `user` restoration use.
//
// WHAT:  Branches only on modelTemporary: retained fields while temporary,
//
//	otherwise the current active pair is the manual pair.
func (a *Agent) manualPair() (string, string) {
	if a.modelTemporary {
		return a.manualModelID, a.manualReasoningLevel
	}
	return a.ModelID, a.ReasoningLevel
}

// modelChange is the model_change tool callback: list, or queue one switch.
func (a *Agent) modelChange(model *string) string {
	if model == nil {
		return a.listEligibleFavorites()
	}
	if a.pendingModelChange != nil {
		return "error: model switch already queued"
	}
	modelID, level, temporary := *model, "", true
	if *model == "user" {
		modelID, level = a.manualPair()
		temporary = false
	} else if !a.isFavorite(*model) {
		return fmt.Sprintf("error: not a favorite: %s", *model)
	} else {
		level = a.Config.FavoriteReasoningLevels[*model]
	}
	prepared, err := a.prepareModel(modelID, level, false)
	if err != nil {
		return "error: " + err.Error()
	}
	a.pendingModelChange = &pendingModelChange{prepared: prepared, temporary: temporary}
	return "Next: " + formatModelPair(prepared.modelID, prepared.level)
}

// listEligibleFavorites returns resolvable favorites with valid saved efforts.
func (a *Agent) listEligibleFavorites() string {
	var lines []string
	for _, modelID := range dedupeFavoriteModels(a.Config.FavoriteModels) {
		level := a.Config.FavoriteReasoningLevels[modelID]
		if _, err := a.prepareModel(modelID, level, false); err != nil {
			continue
		}
		lines = append(lines, formatModelPair(modelID, level))
	}
	if len(lines) == 0 {
		return "No eligible favorites."
	}
	return strings.Join(lines, "\n")
}

// isFavorite reports whether id is an exact entry in FavoriteModels.
func (a *Agent) isFavorite(id string) bool {
	for _, favorite := range a.Config.FavoriteModels {
		if favorite == id {
			return true
		}
	}
	return false
}

// formatModelPair renders the exact ID plus effort only when explicit.
func formatModelPair(modelID, level string) string {
	if level != "" {
		return modelID + " " + level
	}
	return modelID
}

// commitPendingModelChange activates the queued switch at the batch boundary.
//
// WHAT:  Runs through ModelChangeHandler when implemented, otherwise directly.
// HOW:   Pending is cleared before apply runs, so a failed apply cannot retry.
func (a *Agent) commitPendingModelChange() {
	pending := a.pendingModelChange
	if pending == nil {
		return
	}
	a.pendingModelChange = nil
	apply := func() {
		a.activatePreparedModel(pending.prepared, pending.temporary)
	}
	if handler, ok := a.Handler.(ModelChangeHandler); ok {
		handler.ApplyModelChange(apply)
		return
	}
	apply()
}

// SetModelLocalAndSave prepares a manual switch, runs save, then activates.
//
// WHAT:  Save runs before activation, so a save error leaves the active and
//
//	manual pairs untouched with no client rollback needed.
//
// HOW:   Prepare errors keep the `cannot set model` wrapper; save errors and
//
//	a nil save callback keep the `cannot persist telegram state` wrapper.
func (a *Agent) SetModelLocalAndSave(modelID string, save func() error) error {
	if save == nil {
		return errors.New("cannot persist telegram state: save callback is required")
	}
	prepared, err := a.prepareModel(modelID, "", true)
	if err != nil {
		return fmt.Errorf("cannot set model: %w", err)
	}
	if err := save(); err != nil {
		return fmt.Errorf("cannot persist telegram state: %w", err)
	}
	a.activatePreparedModel(prepared, false)
	return nil
}
