// update_check.go — background auto-update check at startup.
// WHAT: launches update.Check in a goroutine and forwards Result.Message() via Handler.OnSystem when non-empty.
// HOW: StartUpdateCheck builds options from buildinfo.Version, Config.UpdateRepoURL, and the AppHome state path;
// runUpdateCheck calls update.Check and reports only non-empty messages.
// Layer: runtime orchestration. Dependencies: internal/buildinfo, internal/platform, internal/update.
package runtime

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/mariusg0000/blazeai/internal/buildinfo"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/update"
)

// StartUpdateCheck launches the background auto-update check for this agent.
func (a *Agent) StartUpdateCheck(ctx context.Context) {
	appHome, err := platform.AppHome()
	if err != nil {
		if a.Handler != nil {
			a.Handler.OnSystem(fmt.Errorf("update check skipped: cannot determine app home: %w", err).Error())
		}
		return
	}
	statePath := filepath.Join(appHome, "update-check.json")
	go a.runUpdateCheck(ctx, update.Options{
		CurrentVersion:  buildinfo.Version,
		SettingsRepoURL: a.Config.UpdateRepoURL,
		StatePath:       statePath,
	})
}

func (a *Agent) runUpdateCheck(ctx context.Context, opts update.Options) {
	res := update.Check(ctx, opts)
	if msg := res.Message(); msg != "" && a.Handler != nil {
		a.Handler.OnSystem(msg)
	}
}
