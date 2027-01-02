// status_test.go — tests for fixed-bottom status-bar placement (editor lane,
// DECSTBM pin), switch confirmation suppression, and the plain fallback.
// Layer: console transport tests. Dependencies: console_test.go helpers.
package console

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
)

// statusBarBG is the dark background escape that starts every status bar.

// TestStartupSplashHasNoStatusBar verifies the splash prints no bar; the bar
// appears only with the first prompt lane.
func TestStartupSplashHasNoStatusBar(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.showStartupSplash()
	if strings.Contains(out.String(), "CTX ") {
		t.Fatalf("splash printed a status bar:\n%q", out.String())
	}
	if !strings.Contains(out.String(), "Session") {
		t.Fatal("splash missing Session section")
	}
}

// TestStatusPinSequences verifies the exact DECSTBM pin/refresh/unpin bytes.
func TestStatusPinSequences(t *testing.T) {
	if got, want := statusPinSequence([]string{"BAR"}, 24, 0), "\x1b7\x1b[r\x1b[24;1H\x1b[2K"+"BAR"+"\x1b[1;23r\x1b8"; got != want {
		t.Fatalf("pin sequence = %q, want %q", got, want)
	}
	if got, want := statusRefreshSequence([]string{"BAR"}, 24), "\x1b7\x1b[r\x1b[24;1H\x1b[2K"+"BAR"+"\x1b[1;23r\x1b8"; got != want {
		t.Fatalf("refresh sequence = %q, want %q", got, want)
	}
	if got, want := statusUnpinSequence(24, 1), "\x1b7\x1b[r\x1b[24;1H\x1b[2K\x1b8"; got != want {
		t.Fatalf("unpin sequence = %q, want %q", got, want)
	}
}

// TestStatusPinSequencesMultiRow verifies a two-row block: the region stops
// above both rows, and a shrink from two rows clears the stale top row.
func TestStatusPinSequencesMultiRow(t *testing.T) {
	lines := []string{"JOB", "BAR"}
	if got, want := statusPinSequence(lines, 24, 0), "\x1b7\x1b[r\x1b[23;1H\x1b[2KJOB\x1b[24;1H\x1b[2KBAR\x1b[1;22r\x1b8"; got != want {
		t.Fatalf("pin sequence = %q, want %q", got, want)
	}
	if got, want := statusRefreshSequence(lines, 24), "\x1b7\x1b[r\x1b[23;1H\x1b[2KJOB\x1b[24;1H\x1b[2KBAR\x1b[1;22r\x1b8"; got != want {
		t.Fatalf("refresh sequence = %q, want %q", got, want)
	}
	if got, want := statusPinSequence([]string{"BAR"}, 24, 2), "\x1b7\x1b[r\x1b[23;1H\x1b[2K\x1b[24;1H\x1b[2KBAR\x1b[1;23r\x1b8"; got != want {
		t.Fatalf("shrink pin sequence = %q, want %q", got, want)
	}
	if got, want := statusUnpinSequence(24, 2), "\x1b7\x1b[r\x1b[23;1H\x1b[2K\x1b[24;1H\x1b[2K\x1b8"; got != want {
		t.Fatalf("unpin sequence = %q, want %q", got, want)
	}
}

// TestPinRefreshFinishStatusBar verifies a pinned turn: pin paints the bar on
// the last row, a phase change repaints it, finish tears the region down and
// prints no plain bar line afterwards.
func TestPinRefreshFinishStatusBar(t *testing.T) {
	c, out := newConsole(mockAgent(t))
	c.statusBarHeightFn = func() int { return 24 }

	c.pinStatusBar()
	if !c.barPinned || c.barHeight != 24 {
		t.Fatalf("pin state = pinned:%v height:%d, want true/24", c.barPinned, c.barHeight)
	}
	if !strings.Contains(out.String(), "\x1b[1;23r") || !strings.Contains(out.String(), "\x1b[24;1H") {
		t.Fatalf("pin output missing scroll region / last row: %q", out.String())
	}

	c.outMu.Lock()
	c.setStatusPhaseLocked("Tool", "shell", 0)
	c.outMu.Unlock()
	if n := strings.Count(out.String(), "\x1b[24;1H"); n != 2 {
		t.Fatalf("bar painted %d times after pin+refresh, want 2: %q", n, out.String())
	}

	out.Reset()
	c.finishStatusBar()
	if c.barPinned {
		t.Fatal("finish left the bar pinned")
	}
	if got := out.String(); got != statusUnpinSequence(24, 1) {
		t.Fatalf("finish output = %q, want unpin sequence only", got)
	}
}

// TestSwitchCommandsShowNoBarOrConfirmation verifies /mode switches print
// neither a confirmation nor a bar line; the updated bar is visible in the next
// prompt lane (buildStatusBar).
func TestSwitchCommandsShowNoBarOrConfirmation(t *testing.T) {
	t.Run("mode", func(t *testing.T) {
		c, out := newConsole(mockAgent(t))
		if _, _, err := c.handleCommand("/mode planning"); err != nil {
			t.Fatalf("/mode error: %v", err)
		}
		if strings.Contains(out.String(), "Agent set to") {
			t.Fatalf("mode switch kept confirmation: %q", out.String())
		}
		if strings.Contains(out.String(), "CTX ") {
			t.Fatalf("mode switch printed a bar line: %q", out.String())
		}
	})
}

// laneEditor wires a raw line editor with the console status lane for tests.
func laneEditor(c *Console, out *bytes.Buffer) *LineEditor {
	e := NewLineEditor(out, nil, nil)
	e.SetStatusLine(c.buildStatusBar)
	e.raw = true
	c.editor = e
	return e
}

// TestShortcutSwitchesUpdateLane verifies keyboard shortcuts repaint the
// editor frame so the lane shows the switched state, while favorites-only
// shortcuts keep the notify lane.
func TestShortcutSwitchesUpdateLane(t *testing.T) {
	t.Run("next favorite model", func(t *testing.T) {
		c, out := newConsole(mockAgent(t))
		laneEditor(c, out)
		c.shortcutNextFavoriteModel()
		if !strings.Contains(out.String(), "CTX ") {
			t.Fatalf("lane missing after Ctrl+\\: %q", out.String())
		}
		if c.Agent.Config.DefaultModel != "test/other-model" {
			t.Errorf("DefaultModel = %q, want test/other-model", c.Agent.Config.DefaultModel)
		}
		appHome, err := platform.AppHome()
		if err != nil {
			t.Fatalf("platform.AppHome() error: %v", err)
		}
		saved, err := os.ReadFile(filepath.Join(appHome, "config", "config.json"))
		if err != nil {
			t.Fatalf("read saved config: %v", err)
		}
		if !strings.Contains(string(saved), `"default_model": "test/other-model"`) {
			t.Errorf("saved config missing default test/other-model: %s", saved)
		}
	})
	t.Run("cycle reasoning", func(t *testing.T) {
		c, out := newConsole(mockReasoningAgent(t))
		laneEditor(c, out)
		c.shortcutCycleReasoning()
		if c.Agent.ReasoningLevel == "" {
			t.Fatal("Ctrl+] did not set a reasoning level")
		}
		if !strings.Contains(out.String(), "CTX ") {
			t.Fatalf("lane missing after Ctrl+]: %q", out.String())
		}
	})
	t.Run("switch repaint clears stale frame with notify active", func(t *testing.T) {
		c, out := newConsole(mockAgent(t))
		editor := laneEditor(c, out)
		editor.SetNotify("Favorite models updated")
		out.Reset()
		c.shortcutNextFavoriteModel()
		if !strings.Contains(out.String(), "\x1b[1A\r\x1b[J") {
			t.Fatalf("switch did not clear the old frame from its origin: %q", out.String())
		}
		if !strings.Contains(out.String(), "CTX ") {
			t.Fatalf("lane missing after switch repaint: %q", out.String())
		}
	})
	t.Run("favorite add keeps notify", func(t *testing.T) {
		c, out := newConsole(mockAgent(t))
		c.Agent.Config.FavoriteModels = []string{"test/test-model"}
		editor := laneEditor(c, out)
		c.shortcutAddFavorite()
		if !editor.NotifyActive() {
			t.Fatal("Ctrl+F confirmation missing from notify lane")
		}
		if !strings.Contains(out.String(), "Model test/test-model already in favorites") {
			t.Fatalf("Ctrl+F confirmation missing already-in-favorites message: %q", out.String())
		}
	})
	t.Run("favorite add reports the model", func(t *testing.T) {
		c, out := newConsole(mockAgent(t))
		c.Agent.Config.FavoriteModels = []string{"test/other-model"}
		editor := laneEditor(c, out)
		c.shortcutAddFavorite()
		if !editor.NotifyActive() {
			t.Fatal("Ctrl+F confirmation missing from notify lane")
		}
		if !strings.Contains(out.String(), "Model test/test-model added to favorites") {
			t.Fatalf("Ctrl+F confirmation missing added-to-favorites message: %q", out.String())
		}
		if !slices.Contains(c.Agent.Config.FavoriteModels, "test/test-model") {
			t.Fatalf("FavoriteModels = %v, want it to contain test/test-model", c.Agent.Config.FavoriteModels)
		}
	})
	t.Run("favorite remove reports the model", func(t *testing.T) {
		c, out := newConsole(mockAgent(t))
		editor := laneEditor(c, out)
		c.shortcutRemoveFavorite()
		if !editor.NotifyActive() {
			t.Fatal("Ctrl+R confirmation missing from notify lane")
		}
		if !strings.Contains(out.String(), "Model test/test-model removed from favorites") {
			t.Fatalf("Ctrl+R confirmation missing removed-from-favorites message: %q", out.String())
		}
		if slices.Contains(c.Agent.Config.FavoriteModels, "test/test-model") {
			t.Fatalf("FavoriteModels = %v, want test/test-model removed", c.Agent.Config.FavoriteModels)
		}
	})
}

// TestShortcutCycleReasoningPersistsManualPair verifies Ctrl+] saves the
// active model/effort as the manual pair without rewriting favorites.
func TestShortcutCycleReasoningPersistsManualPair(t *testing.T) {
	c, out := newConsole(mockReasoningAgent(t))
	laneEditor(c, out)
	c.Agent.Config.FavoriteReasoningLevels = map[string]string{"test/test-model": "high"}
	c.shortcutCycleReasoning()
	if c.Agent.ReasoningLevel != "minimal" {
		t.Fatalf("ReasoningLevel = %q, want minimal", c.Agent.ReasoningLevel)
	}
	if c.Agent.Config.DefaultModel != "test/test-model" || c.Agent.Config.DefaultReasoningLevel != "minimal" {
		t.Fatalf("manual defaults = %q/%q, want test/test-model/minimal", c.Agent.Config.DefaultModel, c.Agent.Config.DefaultReasoningLevel)
	}
	if !slices.Equal(c.Agent.Config.FavoriteModels, []string{"test/test-model", "test/other-model"}) {
		t.Fatalf("FavoriteModels = %v, want unchanged", c.Agent.Config.FavoriteModels)
	}
	if c.Agent.Config.FavoriteReasoningLevels["test/test-model"] != "high" {
		t.Fatalf("FavoriteReasoningLevels = %v, want test/test-model=high preserved", c.Agent.Config.FavoriteReasoningLevels)
	}
	loaded, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load() error: %v", err)
	}
	if loaded.DefaultModel != "test/test-model" || loaded.DefaultReasoningLevel != "minimal" {
		t.Fatalf("saved manual defaults = %q/%q, want test/test-model/minimal", loaded.DefaultModel, loaded.DefaultReasoningLevel)
	}
	if loaded.FavoriteReasoningLevels["test/test-model"] != "high" {
		t.Fatalf("saved FavoriteReasoningLevels = %v, want test/test-model=high", loaded.FavoriteReasoningLevels)
	}
}

// TestShortcutNextFavoritePersistsFavoritePair verifies favorite cycling
// applies the saved favorite effort and persists it as the manual pair.
func TestShortcutNextFavoritePersistsFavoritePair(t *testing.T) {
	c, out := newConsole(mockReasoningAgent(t))
	laneEditor(c, out)
	def := c.Agent.Config.AdapterCatalog.Adapters["test/other-model"]
	def.Capabilities.Reasoning = true
	def.ReasoningLevels = []string{"low", "high"}
	c.Agent.Config.AdapterCatalog.Adapters["test/other-model"] = def
	c.Agent.Config.FavoriteReasoningLevels = map[string]string{"test/other-model": "high"}
	c.shortcutNextFavoriteModel()
	if c.Agent.ModelID != "test/other-model" || c.Agent.ReasoningLevel != "high" {
		t.Fatalf("active pair = %q/%q, want test/other-model/high", c.Agent.ModelID, c.Agent.ReasoningLevel)
	}
	loaded, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load() error: %v", err)
	}
	if loaded.DefaultModel != "test/other-model" || loaded.DefaultReasoningLevel != "high" {
		t.Fatalf("saved manual defaults = %q/%q, want test/other-model/high", loaded.DefaultModel, loaded.DefaultReasoningLevel)
	}
	if !slices.Equal(loaded.FavoriteModels, []string{"test/test-model", "test/other-model"}) {
		t.Fatalf("saved FavoriteModels = %v, want unchanged order", loaded.FavoriteModels)
	}
}

// TestShortcutNextFavoriteInvalidEffortDoesNotPersist verifies an unsupported
// saved favorite effort leaves the active pair and saved defaults untouched.
func TestShortcutNextFavoriteInvalidEffortDoesNotPersist(t *testing.T) {
	c, out := newConsole(mockReasoningAgent(t))
	laneEditor(c, out)
	c.Agent.Config.FavoriteReasoningLevels = map[string]string{"test/other-model": "high"}
	c.Agent.Config.DefaultModel = "test/other-model"
	c.Agent.Config.DefaultReasoningLevel = "sentinel-default"
	prevProvider := c.Agent.Provider
	c.shortcutNextFavoriteModel()
	if c.Agent.ModelID != "test/test-model" || c.Agent.ReasoningLevel != "" {
		t.Fatalf("active pair = %q/%q, want test/test-model/empty", c.Agent.ModelID, c.Agent.ReasoningLevel)
	}
	if c.Agent.Provider != prevProvider {
		t.Fatal("Provider changed after a rejected favorite cycle")
	}
	if c.Agent.Config.DefaultModel != "test/other-model" || c.Agent.Config.DefaultReasoningLevel != "sentinel-default" {
		t.Fatalf("manual defaults = %q/%q, want unchanged sentinels", c.Agent.Config.DefaultModel, c.Agent.Config.DefaultReasoningLevel)
	}
	appHome, err := platform.AppHome()
	if err != nil {
		t.Fatalf("platform.AppHome() error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appHome, "config", "config.json")); !os.IsNotExist(err) {
		t.Fatalf("saved config exists after a rejected favorite cycle, stat err = %v", err)
	}
	if !strings.Contains(out.String(), "Model switch error:") {
		t.Fatalf("output missing model switch error: %q", out.String())
	}
}

// TestShortcutAddFavoriteReasoningLevel verifies Ctrl+F stores the active
// effort for the active model without moving or duplicating the favorite and
// without changing the manual defaults.
func TestShortcutAddFavoriteReasoningLevel(t *testing.T) {
	t.Run("overwrite changed effort", func(t *testing.T) {
		c, out := newConsole(mockReasoningAgent(t))
		laneEditor(c, out)
		c.Agent.Config.FavoriteModels = []string{"test/other-model", "test/test-model"}
		c.Agent.Config.FavoriteReasoningLevels = map[string]string{"test/test-model": "high", "test/other-model": "low"}
		c.Agent.Config.DefaultModel = "test/other-model"
		c.Agent.Config.DefaultReasoningLevel = "sentinel-default"
		if err := c.Agent.SetReasoningLevel("low"); err != nil {
			t.Fatalf("SetReasoningLevel(low) error: %v", err)
		}
		c.shortcutAddFavorite()
		if !slices.Equal(c.Agent.Config.FavoriteModels, []string{"test/other-model", "test/test-model"}) {
			t.Fatalf("FavoriteModels = %v, want unchanged order without duplicates", c.Agent.Config.FavoriteModels)
		}
		if c.Agent.Config.FavoriteReasoningLevels["test/test-model"] != "low" || c.Agent.Config.FavoriteReasoningLevels["test/other-model"] != "low" {
			t.Fatalf("FavoriteReasoningLevels = %v, want test/test-model overwritten to low", c.Agent.Config.FavoriteReasoningLevels)
		}
		if c.Agent.Config.DefaultModel != "test/other-model" || c.Agent.Config.DefaultReasoningLevel != "sentinel-default" {
			t.Fatalf("manual defaults = %q/%q, want unchanged sentinels", c.Agent.Config.DefaultModel, c.Agent.Config.DefaultReasoningLevel)
		}
		if !strings.Contains(out.String(), "Favorite test/test-model updated") {
			t.Fatalf("Ctrl+F confirmation missing updated message: %q", out.String())
		}
		loaded, err := config.Load()
		if err != nil {
			t.Fatalf("config.Load() error: %v", err)
		}
		if loaded.FavoriteReasoningLevels["test/test-model"] != "low" {
			t.Fatalf("saved FavoriteReasoningLevels = %v, want test/test-model=low", loaded.FavoriteReasoningLevels)
		}
	})
	t.Run("clear effort on adapter default", func(t *testing.T) {
		c, out := newConsole(mockReasoningAgent(t))
		laneEditor(c, out)
		c.Agent.Config.FavoriteModels = []string{"test/other-model", "test/test-model"}
		c.Agent.Config.FavoriteReasoningLevels = map[string]string{"test/test-model": "high"}
		c.shortcutAddFavorite()
		if _, ok := c.Agent.Config.FavoriteReasoningLevels["test/test-model"]; ok {
			t.Fatalf("FavoriteReasoningLevels = %v, want test/test-model cleared", c.Agent.Config.FavoriteReasoningLevels)
		}
		if !slices.Equal(c.Agent.Config.FavoriteModels, []string{"test/other-model", "test/test-model"}) {
			t.Fatalf("FavoriteModels = %v, want unchanged order", c.Agent.Config.FavoriteModels)
		}
		if !strings.Contains(out.String(), "Favorite test/test-model updated") {
			t.Fatalf("Ctrl+F confirmation missing updated message: %q", out.String())
		}
	})
	t.Run("unchanged effort keeps already confirmation", func(t *testing.T) {
		c, out := newConsole(mockReasoningAgent(t))
		laneEditor(c, out)
		c.Agent.Config.FavoriteReasoningLevels = map[string]string{"test/test-model": "high"}
		if err := c.Agent.SetReasoningLevel("high"); err != nil {
			t.Fatalf("SetReasoningLevel(high) error: %v", err)
		}
		c.shortcutAddFavorite()
		if !strings.Contains(out.String(), "Model test/test-model already in favorites") {
			t.Fatalf("Ctrl+F confirmation missing already-in-favorites message: %q", out.String())
		}
		if c.Agent.Config.FavoriteReasoningLevels["test/test-model"] != "high" {
			t.Fatalf("FavoriteReasoningLevels = %v, want test/test-model=high", c.Agent.Config.FavoriteReasoningLevels)
		}
	})
	t.Run("new favorite stores effort", func(t *testing.T) {
		c, out := newConsole(mockReasoningAgent(t))
		laneEditor(c, out)
		c.Agent.Config.FavoriteModels = []string{"test/other-model"}
		if err := c.Agent.SetReasoningLevel("low"); err != nil {
			t.Fatalf("SetReasoningLevel(low) error: %v", err)
		}
		c.shortcutAddFavorite()
		if !slices.Equal(c.Agent.Config.FavoriteModels, []string{"test/other-model", "test/test-model"}) {
			t.Fatalf("FavoriteModels = %v, want test/test-model appended", c.Agent.Config.FavoriteModels)
		}
		if c.Agent.Config.FavoriteReasoningLevels["test/test-model"] != "low" {
			t.Fatalf("FavoriteReasoningLevels = %v, want test/test-model=low", c.Agent.Config.FavoriteReasoningLevels)
		}
		if !strings.Contains(out.String(), "Model test/test-model added to favorites") {
			t.Fatalf("Ctrl+F confirmation missing added message: %q", out.String())
		}
	})
}

// TestShortcutRemoveFavoriteRemovesReasoningLevel verifies Ctrl+R removes
// the favorite and its saved effort.
func TestShortcutRemoveFavoriteRemovesReasoningLevel(t *testing.T) {
	c, out := newConsole(mockReasoningAgent(t))
	laneEditor(c, out)
	c.Agent.Config.FavoriteReasoningLevels = map[string]string{"test/test-model": "high"}
	c.shortcutRemoveFavorite()
	if slices.Contains(c.Agent.Config.FavoriteModels, "test/test-model") {
		t.Fatalf("FavoriteModels = %v, want test/test-model removed", c.Agent.Config.FavoriteModels)
	}
	if _, ok := c.Agent.Config.FavoriteReasoningLevels["test/test-model"]; ok {
		t.Fatalf("FavoriteReasoningLevels = %v, want test/test-model removed", c.Agent.Config.FavoriteReasoningLevels)
	}
	if !strings.Contains(out.String(), "Model test/test-model removed from favorites") {
		t.Fatalf("Ctrl+R confirmation missing removed message: %q", out.String())
	}
}

// statusBarModelSegment extracts the plain model segment before the first
// separator from a fully built status bar.
func statusBarModelSegment(t *testing.T, c *Console) string {
	t.Helper()
	plain := stripANSICodes(c.buildStatusBar())
	if strings.Contains(plain, " | ") {
		t.Fatalf("status bar %q must not contain spaced separators", plain)
	}
	if strings.HasPrefix(plain, "|") {
		t.Fatalf("status bar %q must not start with a leading separator", plain)
	}
	end := strings.Index(plain, " · ")
	if end < 0 {
		t.Fatalf("status bar %q has no separator after the model segment", plain)
	}
	return plain[:end]
}

// TestStatusBarModelFrontTruncation verifies the model segment is capped at
// statusModelWidth columns and, only when the ID overflows it, renders as
// "..." plus its last fitting tail within those columns.
func TestStatusBarModelFrontTruncation(t *testing.T) {
	t.Run("short ID unchanged", func(t *testing.T) {
		c, _ := newConsole(mockAgent(t))
		c.Agent.ModelID = "test/test-model"
		c.Agent.WorkDir = "/home/tester"
		if got := statusBarModelSegment(t, c); got != "test/test-model" {
			t.Fatalf("model segment = %q, want unchanged test/test-model", got)
		}
	})

	t.Run("exact reserved width unchanged", func(t *testing.T) {
		c, _ := newConsole(mockAgent(t))
		exact := "provider/deepseek-v4-flash-xy" // exactly statusModelWidth (29) columns
		if got := visibleWidth([]rune(exact)); got != statusModelWidth {
			t.Fatalf("fixture width = %d, want %d", got, statusModelWidth)
		}
		c.Agent.ModelID = exact
		c.Agent.WorkDir = "/home/tester"
		if got := statusBarModelSegment(t, c); got != exact {
			t.Fatalf("model segment = %q, want unchanged %q", got, exact)
		}
	})

	t.Run("long ID truncated to dots plus tail within 29 chars", func(t *testing.T) {
		c, _ := newConsole(mockAgent(t))
		long := "opencode-go/deepseek-v4-flash-extra-long"
		workDir := "/home/tester/abcdefghijklmnopq" // 30 columns
		c.Agent.ModelID = long
		c.Agent.WorkDir = workDir
		want := "..." + long[len(long)-(statusModelWidth-3):]
		got := statusBarModelSegment(t, c)
		if w := visibleWidth([]rune(got)); w != statusModelWidth {
			t.Fatalf("model segment width = %d, want %d: %q", w, statusModelWidth, got)
		}
		if !strings.HasPrefix(got, "...") {
			t.Fatalf("model segment %q must start with ...", got)
		}
		if got != want {
			t.Fatalf("model segment = %q, want ... plus last %d chars %q", got, statusModelWidth-3, want)
		}
		if !strings.HasSuffix(long, strings.TrimPrefix(got, "...")) {
			t.Fatalf("model segment %q is not ... plus the tail of %q", got, long)
		}
	})
}

// TestStatusBarModelTruncatedToLast29 verifies a 36-column model renders as
// "..." plus its last 26 characters, never expanded beyond 29 columns.
func TestStatusBarModelTruncatedToLast29(t *testing.T) {
	c, _ := newConsole(mockAgent(t))
	model := "commandcode/meta/muse-ember-1.1:free"
	wantModel := "..." + model[len(model)-26:] // "..." plus last 26 chars of model
	if tail := model[len(model)-26:]; wantModel != "..."+tail {
		t.Fatalf("fixture tail = %q, want %q", tail, wantModel)
	}
	c.Agent.ModelID = model
	c.Agent.WorkDir = "/home/tester"
	c.Agent.SetMaxContextTokens(40000)

	if got := statusBarModelSegment(t, c); got != wantModel {
		t.Fatalf("model segment = %q, want ... plus last 26 chars %q", got, wantModel)
	}
	plain := stripANSICodes(c.buildStatusBar())
	if !strings.Contains(plain, wantModel) {
		t.Fatalf("status bar must contain truncated model %q: %q", wantModel, plain)
	}
	width := c.terminalWidth() - 1
	if width < 1 {
		width = 1
	}
	if got := visibleWidth([]rune(plain)); got > width || strings.HasSuffix(plain, " ") {
		t.Fatalf("status bar width = %d, want <= %d without padding: %q", got, width, plain)
	}
}

// TestStatusBarFitsTerminalWidth verifies a long work dir is trimmed so the
// visible bar never exceeds terminalWidth()-1 while the model segment is
// held to "..." plus its last 26 characters within 29 columns.
func TestStatusBarFitsTerminalWidth(t *testing.T) {
	c, _ := newConsole(mockAgent(t))
	model := "provider/deepseek-v4-flash-xyz" // 30 columns; displayed as "..." plus its last 26 chars
	wantModel := "..." + model[len(model)-26:]
	c.Agent.ModelID = model
	c.Agent.WorkDir = "/home/tester/projects/very/long/nested/working/directory/path"

	plain := stripANSICodes(c.buildStatusBar())
	width := c.terminalWidth() - 1
	if width < 1 {
		width = 1
	}
	if got := visibleWidth([]rune(plain)); got > width || strings.HasSuffix(plain, " ") {
		t.Fatalf("status bar width = %d, want <= %d without padding: %q", got, width, plain)
	}
	if got := statusBarModelSegment(t, c); got != wantModel {
		t.Fatalf("model segment = %q, want ... plus last 26 chars %q", got, wantModel)
	}
	if strings.Contains(plain, c.Agent.WorkDir) || !strings.Contains(plain, "...") {
		t.Fatalf("long work dir was not trimmed: %q", plain)
	}
	if strings.Contains(plain, " | ") {
		t.Fatalf("status bar %q must not contain spaced separators", plain)
	}
}

// TestTruncateModelTailRuneSafety verifies a non-ASCII model ID is never split
// mid-rune, keeps "..." plus the longest fitting tail, and stays within the
// reserved display width.
func TestTruncateModelTailRuneSafety(t *testing.T) {
	long := "provider/" + strings.Repeat("\u6a21", 20) // 9 columns + 40 wide columns
	got := truncateModelTail(long, statusModelWidth)
	if !utf8.ValidString(got) {
		t.Fatalf("truncated model %q is not valid UTF-8", got)
	}
	if !strings.HasPrefix(got, "...") {
		t.Fatalf("truncated model %q must start with ...", got)
	}
	if w := visibleWidth([]rune(got)); w > statusModelWidth {
		t.Fatalf("truncated model width = %d, want <= %d: %q", w, statusModelWidth, got)
	}
	if !strings.HasSuffix(long, strings.TrimPrefix(got, "...")) {
		t.Fatalf("truncated model %q does not preserve the end of %q", got, long)
	}
	// "..." takes 3 columns; each wide rune occupies 2, so 13 fit in 29
	// (3 + 26), while 14 would need 31.
	if want := "..." + strings.Repeat("\u6a21", 13); got != want {
		t.Fatalf("truncated model = %q, want %q", got, want)
	}
}

// TestFormatStatusTokens verifies k and M suffixes in the status bar.
func TestFormatStatusTokens(t *testing.T) {
	cases := map[int]string{1000000: "1M", 1500000: "1.5M", 128000: "128k", 9500: "9.5k"}
	for n, want := range cases {
		if got := formatStatusTokens(n); got != want {
			t.Fatalf("formatStatusTokens(%d) = %q, want %q", n, got, want)
		}
	}
}

// TestStatusBarShowsContextMax verifies CTX shows used/threshold/max with the
// max colored red and the threshold green while below 80% of max.
func TestStatusBarShowsContextMax(t *testing.T) {
	c, _ := newConsole(mockAgent(t))
	c.Agent.SetMaxContextTokens(40000)
	c.lastPromptTokens.Store(12000)
	c.contextMax = 128000
	c.contextMaxModel = c.Agent.ModelID

	bar := c.buildStatusBar()
	if plain := stripANSICodes(bar); !strings.Contains(plain, "CTX 12k/40k/128k") {
		t.Fatalf("status bar missing CTX 12k/40k/128k: %q", plain)
	}
	if !strings.Contains(bar, colorGreen+"40k") {
		t.Fatalf("threshold not green: %q", bar)
	}
	if !strings.Contains(bar, colorRed+"128k") {
		t.Fatalf("max not red: %q", bar)
	}
}

// TestStatusBarThresholdWarnsAboveEightyPercent verifies the threshold turns
// yellow when it exceeds 80% of the known max.
func TestStatusBarThresholdWarnsAboveEightyPercent(t *testing.T) {
	c, _ := newConsole(mockAgent(t))
	c.Agent.SetMaxContextTokens(110000)
	c.contextMax = 128000
	c.contextMaxModel = c.Agent.ModelID

	if bar := c.buildStatusBar(); !strings.Contains(bar, colorOrange+"110k") {
		t.Fatalf("threshold not yellow above 80%% of max: %q", bar)
	}
}

// TestStatusBarHidesUnknownContextMax verifies the max field is omitted when
// it is 0 or was cached for another model.
func TestStatusBarHidesUnknownContextMax(t *testing.T) {
	cases := map[string]struct {
		max   int
		model string
	}{
		"zero":        {max: 0, model: "test/test-model"},
		"other model": {max: 128000, model: "test/other-model"},
	}
	for name, tc := range cases {
		c, _ := newConsole(mockAgent(t))
		c.Agent.SetMaxContextTokens(40000)
		c.lastPromptTokens.Store(12000)
		c.contextMax = tc.max
		c.contextMaxModel = tc.model

		plain := strings.TrimRight(stripANSICodes(c.buildStatusBar()), " ")
		if !strings.HasSuffix(plain, "CTX 12k/40k") {
			t.Fatalf("%s: status bar does not end with CTX 12k/40k: %q", name, plain)
		}
	}
}

// TestRefreshContextMaxLlamaCpp verifies the probed llama.cpp n_ctx is cached
// for the active model.
func TestRefreshContextMaxLlamaCpp(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/props" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"default_generation_settings":{"n_ctx":128000}}`)
	}))
	defer srv.Close()

	c, out := newConsole(mockAgent(t))
	c.Agent.Config.Providers[0].Server = "llamacpp"
	c.Agent.Config.Providers[0].Endpoint = srv.URL + "/v1"
	c.refreshContextMax()
	if c.contextMax != 128000 || c.contextMaxModel != c.Agent.ModelID {
		t.Fatalf("contextMax = %d for %q, want 128000 for active model", c.contextMax, c.contextMaxModel)
	}
	if out.Len() != 0 {
		t.Fatalf("refresh printed output: %q", out.String())
	}
}

// TestRefreshContextMaxLowersThresholdOverCap verifies a probed local max lowers
// an over-cap threshold to 88% of the max and persists it.
func TestRefreshContextMaxLowersThresholdOverCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/props" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"default_generation_settings":{"n_ctx":128000}}`)
	}))
	defer srv.Close()

	c, out := newConsole(mockAgent(t))
	c.Agent.Config.Providers[0].Server = "llamacpp"
	c.Agent.Config.Providers[0].Endpoint = srv.URL + "/v1"
	c.Agent.Config.Providers[0].AuthType = config.NoAuthType
	c.Agent.Config.Providers[0].APIKey = ""
	c.Agent.SetMaxContextTokens(200000)
	c.Agent.Config.Compaction.MaxContextTokens = 200000
	c.refreshContextMax()
	if c.contextMax != 128000 || c.contextMaxModel != c.Agent.ModelID {
		t.Fatalf("contextMax = %d for %q, want 128000 for active model", c.contextMax, c.contextMaxModel)
	}
	if got := c.Agent.MaxContextTokens(); got != 112640 {
		t.Fatalf("agent threshold = %d, want 112640", got)
	}
	loaded, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load() error: %v", err)
	}
	if loaded.Compaction.MaxContextTokens != 112640 {
		t.Fatalf("saved threshold = %d, want 112640", loaded.Compaction.MaxContextTokens)
	}
	if out.Len() != 0 {
		t.Fatalf("refresh printed output: %q", out.String())
	}
}

// TestRefreshContextMaxDeclared verifies the declared ContextTokens fallback
// when no local server is probed (provider Server is empty).
func TestRefreshContextMaxDeclared(t *testing.T) {
	t.Run("declared max lowers over-cap threshold", func(t *testing.T) {
		c, _ := newConsole(mockAgent(t))
		def := c.Agent.Config.AdapterCatalog.Adapters["test/test-model"]
		def.ContextTokens = 200000
		c.Agent.Config.AdapterCatalog.Adapters["test/test-model"] = def
		c.Agent.SetMaxContextTokens(300000)
		c.Agent.Config.Compaction.MaxContextTokens = 300000
		c.refreshContextMax()
		if c.contextMax != 200000 || c.contextMaxModel != c.Agent.ModelID {
			t.Fatalf("contextMax = %d for %q, want 200000 for active model", c.contextMax, c.contextMaxModel)
		}
		if got := c.Agent.MaxContextTokens(); got != 176000 {
			t.Fatalf("agent threshold = %d, want 176000", got)
		}
		if got := c.Agent.Config.Compaction.MaxContextTokens; got != 176000 {
			t.Fatalf("config threshold = %d, want 176000", got)
		}
		loaded, err := config.Load()
		if err != nil {
			t.Fatalf("config.Load() error: %v", err)
		}
		if loaded.Compaction.MaxContextTokens != 176000 {
			t.Fatalf("saved threshold = %d, want 176000", loaded.Compaction.MaxContextTokens)
		}
		if plain := stripANSICodes(c.buildStatusBar()); !strings.Contains(plain, "CTX 0/176k/200k") {
			t.Fatalf("status bar missing CTX 0/176k/200k: %q", plain)
		}
	})
	t.Run("declared large max caps at 400k ceiling", func(t *testing.T) {
		c, _ := newConsole(mockAgent(t))
		def := c.Agent.Config.AdapterCatalog.Adapters["test/test-model"]
		def.ContextTokens = 1048576
		c.Agent.Config.AdapterCatalog.Adapters["test/test-model"] = def
		c.Agent.SetMaxContextTokens(500000)
		c.Agent.Config.Compaction.MaxContextTokens = 500000
		c.refreshContextMax()
		if c.contextMax != 1048576 || c.contextMaxModel != c.Agent.ModelID {
			t.Fatalf("contextMax = %d for %q, want 1048576 for active model", c.contextMax, c.contextMaxModel)
		}
		if got := c.Agent.MaxContextTokens(); got != 400000 {
			t.Fatalf("agent threshold = %d, want 400000", got)
		}
		if got := c.Agent.Config.Compaction.MaxContextTokens; got != 400000 {
			t.Fatalf("config threshold = %d, want 400000", got)
		}
		loaded, err := config.Load()
		if err != nil {
			t.Fatalf("config.Load() error: %v", err)
		}
		if loaded.Compaction.MaxContextTokens != 400000 {
			t.Fatalf("saved threshold = %d, want 400000", loaded.Compaction.MaxContextTokens)
		}
		if plain := stripANSICodes(c.buildStatusBar()); !strings.Contains(plain, "/1M") {
			t.Fatalf("status bar missing /1M: %q", plain)
		}
	})
	t.Run("no declared max leaves threshold unchanged", func(t *testing.T) {
		c, _ := newConsole(mockAgent(t))
		c.Agent.SetMaxContextTokens(100000)
		c.Agent.Config.Compaction.MaxContextTokens = 100000
		c.refreshContextMax()
		if c.contextMax != 0 {
			t.Fatalf("contextMax = %d, want 0", c.contextMax)
		}
		if got := c.Agent.MaxContextTokens(); got != 100000 {
			t.Fatalf("agent threshold = %d, want 100000", got)
		}
		if got := c.Agent.Config.Compaction.MaxContextTokens; got != 100000 {
			t.Fatalf("config threshold = %d, want 100000", got)
		}
	})
}

// TestRefreshContextMaxClosedServer verifies an unreachable server stores 0
// silently.
func TestRefreshContextMaxClosedServer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()

	c, out := newConsole(mockAgent(t))
	c.Agent.Config.Providers[0].Server = "llamacpp"
	c.Agent.Config.Providers[0].Endpoint = url + "/v1"
	c.contextMax = 5
	c.refreshContextMax()
	if c.contextMax != 0 {
		t.Fatalf("contextMax = %d, want 0 for closed server", c.contextMax)
	}
	if out.Len() != 0 {
		t.Fatalf("refresh printed output: %q", out.String())
	}
}
