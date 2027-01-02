// awake_command.go — /awake console command for sleep prevention.
// Purpose: let the user toggle sleep prevention from the console, persist the
// chosen state and script, verify a hook before enabling it, and run one
// model setup turn when no usable script is configured.
// Responsibility: the command owns the Enabled/Disabled picker, the enable
// flow (probe, optional setup turn, reload, probe), and persisting the awake
// object; the awake controller owns the live hook.
// Integration boundary: disabling preserves the recorded script and stops the
// hook through the controller; enabling applies live through the controller
// only after the probe succeeds.
// Layer: transport (console). Dependencies: internal/config, internal/console only.
package console

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/mariusg0000/blazeai/internal/atomicfile"
	"github.com/mariusg0000/blazeai/internal/config"
)

// awakeSetupInstructions is the setup-turn prompt for /awake when no usable
// script is configured; %s is the config file path.
const awakeSetupInstructions = "Sleep prevention setup: the user ran /awake and chose Enabled, but no usable hook script is configured. Load the blazeai-help-config skill and follow its sleep-prevention setup section. Identify this machine's suspend manager, create a local executable script that acquires an OS suspend inhibitor for this session, prints READY as its first stdout line only after acquiring the inhibitor, keeps running with stdin open, and releases the inhibitor and exits cleanly when stdin reaches EOF. Verify the script by running it, checking the READY line, closing its stdin, and checking that it exits cleanly. Then record only the awake object in the config file %s: set awake.script to the script's absolute path and awake.state to disabled. Do not change any other config value and do not print unrelated config values. Report the script path and how you verified it."

// awakeProbeFunc verifies a hook script by starting it and stopping it again.
var awakeProbeFunc = func(script string) error {
	hook, err := StartAwakeHook(script)
	if err != nil {
		return err
	}
	return hook.Stop()
}

// awakeSetupFunc runs the one model setup turn used when no usable script is configured.
var awakeSetupFunc = func(c *Console, instructions string) error {
	return c.runAwakeSetupTurn(instructions)
}

// handleAwake runs /awake: pick Enabled or Disabled, then persist and apply.
//
// WHAT:  Cancelling the picker writes nothing; disabling keeps the script;
// enabling probes an existing script, or when only a missing script is
// configured runs one setup turn and probes the recorded script, before
// applying live.
// RETURNS: error — missing controller/config, picker read error, probe,
// setup, save, or apply failure; nil on cancel or successful toggle.
func (c *Console) handleAwake() error {
	if c.awake == nil {
		return fmt.Errorf("sleep prevention is unavailable in this console")
	}
	if c.Agent == nil || c.Agent.Config == nil {
		return fmt.Errorf("configuration is not available")
	}
	enabledNow, script := c.awake.snapshot()
	current := 1
	if enabledNow {
		current = 0
	}
	idx, err := Pick(c.Out, c.readInteractiveLine, "Prevent automatic suspend", []PickItem{{Label: "Enabled"}, {Label: "Disabled"}}, current, c.terminalWidth()-1)
	if errors.Is(err, ErrPickCancelled) {
		return nil
	}
	if err != nil {
		return err
	}
	if idx == 1 {
		if err := c.saveAwake(config.AwakeDisabled, script); err != nil {
			return err
		}
		if err := c.awake.setEnabled(false, script); err != nil {
			return err
		}
		fmt.Fprintln(c.Out, "Sleep prevention: disabled")
		return nil
	}
	missing, err := awakeScriptMissing(script)
	if err != nil {
		return err
	}
	if !missing {
		if err := awakeProbeFunc(script); err != nil {
			return fmt.Errorf("sleep prevention hook %s failed verification: %w", script, err)
		}
		if err := c.applyAwakeEnabled(script); err != nil {
			return err
		}
		fmt.Fprintln(c.Out, "Sleep prevention: enabled")
		return nil
	}
	if enabledNow {
		if err := c.saveAwake(config.AwakeDisabled, script); err != nil {
			return err
		}
	}
	c.awake.suspendAcquire()
	path, err := config.ConfigPath()
	if err != nil {
		return fmt.Errorf("cannot locate config file: %w", err)
	}
	instructions := fmt.Sprintf(awakeSetupInstructions, path)
	if err := awakeSetupFunc(c, instructions); err != nil {
		return fmt.Errorf("sleep prevention setup failed: %w", err)
	}
	loadedState, loadedScript, err := loadAwakeScript(path)
	if err != nil {
		return fmt.Errorf("sleep prevention setup did not record a usable script: %w", err)
	}
	if loadedState == config.AwakeEnabled {
		stateErr := fmt.Errorf("sleep prevention setup did not record a usable script: awake.state %q in %s must be %q", loadedState, path, config.AwakeDisabled)
		if saveErr := c.saveAwake(config.AwakeDisabled, loadedScript); saveErr != nil {
			_ = c.awake.setEnabled(false, loadedScript)
			return fmt.Errorf("%v; recording the script as disabled also failed: %v", stateErr, saveErr)
		}
		_ = c.awake.setEnabled(false, loadedScript)
		return stateErr
	}
	if err := awakeProbeFunc(loadedScript); err != nil {
		probeErr := fmt.Errorf("sleep prevention hook %s failed verification: %w", loadedScript, err)
		if saveErr := c.saveAwake(config.AwakeDisabled, loadedScript); saveErr != nil {
			_ = c.awake.setEnabled(false, loadedScript)
			return fmt.Errorf("%v; recording the script as disabled also failed: %v", probeErr, saveErr)
		}
		_ = c.awake.setEnabled(false, loadedScript)
		return probeErr
	}
	if err := c.applyAwakeEnabled(loadedScript); err != nil {
		return err
	}
	fmt.Fprintln(c.Out, "Sleep prevention: enabled")
	return nil
}

// awakeScriptMissing reports whether script is empty or does not exist.
// An existing file (executable or not, directory or not) is not missing;
// the probe decides whether it works.
func awakeScriptMissing(script string) (bool, error) {
	if script == "" {
		return true, nil
	}
	if !filepath.IsAbs(script) {
		return false, fmt.Errorf("sleep prevention hook %q must be an absolute path", script)
	}
	if _, err := os.Stat(script); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return false, fmt.Errorf("cannot inspect sleep prevention hook %s: %w", script, err)
	}
	return false, nil
}

// runAwakeSetupTurn runs the one model setup turn for /awake.
//
// WHAT:  Frames the turn like a normal turn (title, reset state, pinned bar)
// and runs instructions through runAgentTurn with Ctrl+C abort support.
func (c *Console) runAwakeSetupTurn(instructions string) error {
	c.setTerminalTitle(true)
	c.resetTurnState()
	c.pinStatusBar()
	defer c.finishStatusBar()
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	err := c.runAgentTurn(instructions, interrupts)
	signal.Stop(interrupts)
	c.lockOutput()
	c.closeOutputLine()
	c.unlockOutput()
	return err
}

// saveAwake persists state and script by rewriting only the awake key.
//
// WHAT:  Reads the current config file, replaces only its "awake" value
// (preserving every other top-level key as raw JSON), and writes it back
// atomically with mode 0600; cfg.Awake is updated only after a successful
// write, so a failure leaves the live value unchanged. It does not call
// cfg.Save(), so model_adapters.json is not rewritten.
// HOW:   Callers pass valid states/scripts already checked (config load,
// loadAwakeScript, snapshot), so no validation is duplicated here.
func (c *Console) saveAwake(state, script string) error {
	if c.Agent == nil || c.Agent.Config == nil {
		return fmt.Errorf("configuration is not available")
	}
	cfg := c.Agent.Config
	path, err := config.ConfigPath()
	if err != nil {
		return fmt.Errorf("cannot save config: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cannot save config: %w", err)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return fmt.Errorf("cannot save config: %w", err)
	}
	if root == nil {
		return fmt.Errorf("cannot save config: %w", errors.New("config root is null"))
	}
	awakeJSON, err := json.Marshal(&config.AwakeConfig{State: state, Script: script})
	if err != nil {
		return fmt.Errorf("cannot save config: %w", err)
	}
	root["awake"] = awakeJSON
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return fmt.Errorf("cannot save config: %w", err)
	}
	out = append(out, '\n')
	if err := atomicfile.Write(path, out, 0600); err != nil {
		return fmt.Errorf("cannot save config: %w", err)
	}
	cfg.Awake = &config.AwakeConfig{State: state, Script: script}
	return nil
}

// applyAwakeEnabled persists the enabled state, then applies it live.
//
// WHAT:  A live-apply failure reverts the persisted state to disabled and
// disables the controller, so config and live state stay disabled together.
func (c *Console) applyAwakeEnabled(script string) error {
	if err := c.saveAwake(config.AwakeEnabled, script); err != nil {
		return err
	}
	if err := c.awake.setEnabled(true, script); err != nil {
		if revertErr := c.saveAwake(config.AwakeDisabled, script); revertErr != nil {
			_ = c.awake.setEnabled(false, script)
			return fmt.Errorf("sleep prevention could not be enabled: %w (additionally, recording the disabled state failed: %v)", err, revertErr)
		}
		_ = c.awake.setEnabled(false, script)
		return fmt.Errorf("sleep prevention could not be enabled: %w", err)
	}
	return nil
}

// loadAwakeScript reads the awake object recorded in the config file at path.
//
// WHAT:  Changes no live config; the caller decides what to persist or apply.
// RETURNS: the recorded state and absolute script path; error naming the
// value and path when the recorded state or script is invalid.
func loadAwakeScript(path string) (string, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", fmt.Errorf("cannot read %s: %w", path, err)
	}
	var decoded struct {
		Awake *config.AwakeConfig `json:"awake"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return "", "", fmt.Errorf("cannot parse %s: %w", path, err)
	}
	if decoded.Awake == nil || decoded.Awake.Script == "" {
		return "", "", fmt.Errorf("awake.script is not recorded in %s", path)
	}
	if !filepath.IsAbs(decoded.Awake.Script) {
		return "", "", fmt.Errorf("awake.script %q in %s must be an absolute path", decoded.Awake.Script, path)
	}
	if decoded.Awake.State != config.AwakeEnabled && decoded.Awake.State != config.AwakeDisabled {
		return "", "", fmt.Errorf("awake.state %q in %s must be %q or %q", decoded.Awake.State, path, config.AwakeEnabled, config.AwakeDisabled)
	}
	return decoded.Awake.State, decoded.Awake.Script, nil
}
