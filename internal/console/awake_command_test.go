// awake_command_test.go — tests for the /awake console command.
// Purpose: exercise the Enabled/Disabled picker, persistence, live apply,
// probe failure, and the one setup turn when no usable script is configured,
// against /bin/sh logging scripts in t.TempDir().
// Layer: test harness. Dependencies: Go testing and /bin/sh.
// Integration boundary: HOME is a temp dir per test; config assertions load
// the saved config from disk and compare the controller snapshot.
package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
)

func restoreAwakeSeams(t *testing.T) {
	t.Helper()
	origProbe := awakeProbeFunc
	origSetup := awakeSetupFunc
	t.Cleanup(func() {
		awakeProbeFunc = origProbe
		awakeSetupFunc = origSetup
	})
}

func newAwakeCommandConsole(t *testing.T, state, script string) (*Console, *bytes.Buffer) {
	t.Helper()
	agent := mockAgent(t)
	agent.Config.Awake = &config.AwakeConfig{State: state, Script: script}
	if err := agent.Config.Save(); err != nil {
		t.Fatalf("save awake config: %v", err)
	}
	c := NewConsole(agent)
	out := &bytes.Buffer{}
	c.Out = out
	return c, out
}

func feedAwakeCommandStdin(t *testing.T, input string) {
	t.Helper()
	stdin := os.Stdin
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error: %v", err)
	}
	t.Cleanup(func() {
		os.Stdin = stdin
		_ = reader.Close()
	})
	os.Stdin = reader
	if _, err := writer.WriteString(input); err != nil {
		t.Fatalf("stdin write error: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("stdin close error: %v", err)
	}
}

func loadAwakeTestConfig(t *testing.T) *config.Config {
	t.Helper()
	loaded, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load() error: %v", err)
	}
	if loaded.Awake == nil {
		t.Fatal("loaded config awake object is nil")
	}
	return loaded
}

func newLoggingAwakeScript(t *testing.T) (string, string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "awake.log")
	script := writeAwakeHookScript(t, loggingAwakeScriptBody(log))
	return script, log
}

func TestAwakeCommandCancelNoWrites(t *testing.T) {
	restoreAwakeSeams(t)
	script, _ := newLoggingAwakeScript(t)
	c, out := newAwakeCommandConsole(t, config.AwakeDisabled, script)
	enabledBefore, scriptBefore := c.awake.snapshot()
	configPath, err := config.ConfigPath()
	if err != nil {
		t.Fatalf("config.ConfigPath() error: %v", err)
	}
	before, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config before cancel: %v", err)
	}
	feedAwakeCommandStdin(t, "0\n")

	handled, exit, err := c.handleCommand("/awake")
	if err != nil || !handled || exit {
		t.Fatalf("handled=%v exit=%v err=%v, want handled nil error", handled, exit, err)
	}
	if !strings.Contains(out.String(), "Enabled") || !strings.Contains(out.String(), "Disabled") {
		t.Fatalf("output missing picker labels: %q", out.String())
	}
	if !strings.Contains(stripANSICodes(out.String()), "✓ 2") {
		t.Fatalf("output missing checked Disabled picker item: %q", stripANSICodes(out.String()))
	}
	after, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config after cancel: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("config file changed on cancel:\nbefore: %s\nafter:  %s", before, after)
	}
	loaded := loadAwakeTestConfig(t)
	if loaded.Awake.State != config.AwakeDisabled {
		t.Fatalf("loaded awake state = %q, want %q", loaded.Awake.State, config.AwakeDisabled)
	}
	enabledAfter, scriptAfter := c.awake.snapshot()
	if enabledAfter != enabledBefore || scriptAfter != scriptBefore {
		t.Fatalf("snapshot changed: (%v, %q) -> (%v, %q)", enabledBefore, scriptBefore, enabledAfter, scriptAfter)
	}
}

func TestAwakeCommandEnableValidScript(t *testing.T) {
	restoreAwakeSeams(t)
	script, _ := newLoggingAwakeScript(t)
	c, out := newAwakeCommandConsole(t, config.AwakeDisabled, script)
	feedAwakeCommandStdin(t, "1\n")

	handled, exit, err := c.handleCommand("/awake")
	if err != nil || !handled || exit {
		t.Fatalf("handled=%v exit=%v err=%v, want handled nil error", handled, exit, err)
	}
	loaded := loadAwakeTestConfig(t)
	if loaded.Awake.State != config.AwakeEnabled || loaded.Awake.Script != script {
		t.Fatalf("loaded awake = %q/%q, want %q/%q", loaded.Awake.State, loaded.Awake.Script, config.AwakeEnabled, script)
	}
	enabled, snapScript := c.awake.snapshot()
	if !enabled || snapScript != script {
		t.Fatalf("snapshot = (%v, %q), want (true, %q)", enabled, snapScript, script)
	}
	if !strings.Contains(out.String(), "Sleep prevention: enabled") {
		t.Fatalf("output missing enabled line: %q", out.String())
	}
}

func TestAwakeCommandDisableRetainsScriptAndStopsHook(t *testing.T) {
	restoreAwakeSeams(t)
	script, log := newLoggingAwakeScript(t)
	c, out := newAwakeCommandConsole(t, config.AwakeEnabled, script)
	if err := c.awake.begin(); err != nil {
		t.Fatalf("awake begin: %v", err)
	}
	t.Cleanup(func() {
		if err := c.awake.end(); err != nil {
			t.Errorf("awake end: %v", err)
		}
	})
	feedAwakeCommandStdin(t, "2\n")

	handled, exit, err := c.handleCommand("/awake")
	if err != nil || !handled || exit {
		t.Fatalf("handled=%v exit=%v err=%v, want handled nil error", handled, exit, err)
	}
	if !strings.Contains(stripANSICodes(out.String()), "✓ 1") {
		t.Fatalf("output missing checked Enabled picker item: %q", stripANSICodes(out.String()))
	}
	loaded := loadAwakeTestConfig(t)
	if loaded.Awake.State != config.AwakeDisabled || loaded.Awake.Script != script {
		t.Fatalf("loaded awake = %q/%q, want %q/%q", loaded.Awake.State, loaded.Awake.Script, config.AwakeDisabled, script)
	}
	enabled, snapScript := c.awake.snapshot()
	if enabled || snapScript != script {
		t.Fatalf("snapshot = (%v, %q), want (false, %q)", enabled, snapScript, script)
	}
	waitAwakeLogCount(t, log, "stop\n", 1)
}

func TestAwakeCommandMissingScriptSetupAppliesLive(t *testing.T) {
	restoreAwakeSeams(t)
	script, _ := newLoggingAwakeScript(t)
	c, _ := newAwakeCommandConsole(t, config.AwakeDisabled, "")
	calls := 0
	captured := ""
	awakeSetupFunc = func(cc *Console, instructions string) error {
		calls++
		captured = instructions
		cc.Agent.Config.Awake = &config.AwakeConfig{State: config.AwakeDisabled, Script: script}
		return cc.Agent.Config.Save()
	}
	feedAwakeCommandStdin(t, "1\n")

	handled, exit, err := c.handleCommand("/awake")
	if err != nil || !handled || exit {
		t.Fatalf("handled=%v exit=%v err=%v, want handled nil error", handled, exit, err)
	}
	if calls != 1 {
		t.Fatalf("setup calls = %d, want 1", calls)
	}
	path, err := config.ConfigPath()
	if err != nil {
		t.Fatalf("config.ConfigPath() error: %v", err)
	}
	for _, want := range []string{"blazeai-help-config", "READY", "awake.state to disabled", "Do not change any other config value", path} {
		if !strings.Contains(captured, want) {
			t.Fatalf("captured instructions missing %q: %q", want, captured)
		}
	}
	loaded := loadAwakeTestConfig(t)
	if loaded.Awake.State != config.AwakeEnabled || loaded.Awake.Script != script {
		t.Fatalf("loaded awake = %q/%q, want %q/%q", loaded.Awake.State, loaded.Awake.Script, config.AwakeEnabled, script)
	}
	enabled, snapScript := c.awake.snapshot()
	if !enabled || snapScript != script {
		t.Fatalf("snapshot = (%v, %q), want (true, %q)", enabled, snapScript, script)
	}
}

func TestAwakeCommandSetupFailureLeavesDisabled(t *testing.T) {
	restoreAwakeSeams(t)
	c, _ := newAwakeCommandConsole(t, config.AwakeDisabled, "")
	awakeSetupFunc = func(cc *Console, instructions string) error {
		return errors.New("model unavailable")
	}
	feedAwakeCommandStdin(t, "1\n")

	_, _, err := c.handleCommand("/awake")
	if err == nil || !strings.Contains(err.Error(), "sleep prevention setup failed") {
		t.Fatalf("err = %v, want sleep prevention setup failed", err)
	}
	loaded := loadAwakeTestConfig(t)
	if loaded.Awake.State != config.AwakeDisabled {
		t.Fatalf("loaded awake state = %q, want %q", loaded.Awake.State, config.AwakeDisabled)
	}
	enabled, _ := c.awake.snapshot()
	if enabled {
		t.Fatal("snapshot enabled, want disabled")
	}
}

func TestAwakeCommandPartialSetupLeavesDisabled(t *testing.T) {
	restoreAwakeSeams(t)
	c, _ := newAwakeCommandConsole(t, config.AwakeDisabled, "")
	awakeSetupFunc = func(cc *Console, instructions string) error {
		return nil
	}
	feedAwakeCommandStdin(t, "1\n")

	_, _, err := c.handleCommand("/awake")
	if err == nil || !strings.Contains(err.Error(), "did not record") {
		t.Fatalf("err = %v, want did not record", err)
	}
	loaded := loadAwakeTestConfig(t)
	if loaded.Awake.State != config.AwakeDisabled {
		t.Fatalf("loaded awake state = %q, want %q", loaded.Awake.State, config.AwakeDisabled)
	}
	enabled, _ := c.awake.snapshot()
	if enabled {
		t.Fatal("snapshot enabled, want disabled")
	}
}

func TestAwakeCommandExistingScriptProbeFailure(t *testing.T) {
	restoreAwakeSeams(t)
	script, _ := newLoggingAwakeScript(t)
	c, _ := newAwakeCommandConsole(t, config.AwakeDisabled, script)
	setupCalls := 0
	awakeProbeFunc = func(string) error {
		return errors.New("probe failed")
	}
	awakeSetupFunc = func(cc *Console, instructions string) error {
		setupCalls++
		return nil
	}
	feedAwakeCommandStdin(t, "1\n")

	_, _, err := c.handleCommand("/awake")
	if err == nil || !strings.Contains(err.Error(), "failed verification") {
		t.Fatalf("err = %v, want failed verification", err)
	}
	if setupCalls != 0 {
		t.Fatalf("setup calls = %d, want 0", setupCalls)
	}
	loaded := loadAwakeTestConfig(t)
	if loaded.Awake.State != config.AwakeDisabled || loaded.Awake.Script != script {
		t.Fatalf("loaded awake = %q/%q, want %q/%q", loaded.Awake.State, loaded.Awake.Script, config.AwakeDisabled, script)
	}
	enabled, _ := c.awake.snapshot()
	if enabled {
		t.Fatal("snapshot enabled, want disabled")
	}
}

func TestAwakeCommandSetupScriptProbeFailureLeavesDisabled(t *testing.T) {
	restoreAwakeSeams(t)
	script, _ := newLoggingAwakeScript(t)
	c, _ := newAwakeCommandConsole(t, config.AwakeDisabled, "")
	awakeSetupFunc = func(cc *Console, instructions string) error {
		cc.Agent.Config.Awake = &config.AwakeConfig{State: config.AwakeDisabled, Script: script}
		return cc.Agent.Config.Save()
	}
	awakeProbeFunc = func(string) error {
		return errors.New("probe failed")
	}
	feedAwakeCommandStdin(t, "1\n")

	_, _, err := c.handleCommand("/awake")
	if err == nil || !strings.Contains(err.Error(), "failed verification") {
		t.Fatalf("err = %v, want failed verification", err)
	}
	loaded := loadAwakeTestConfig(t)
	if loaded.Awake.State != config.AwakeDisabled || loaded.Awake.Script != script {
		t.Fatalf("loaded awake = %q/%q, want %q/%q", loaded.Awake.State, loaded.Awake.Script, config.AwakeDisabled, script)
	}
	enabled, snapScript := c.awake.snapshot()
	if enabled || snapScript != script {
		t.Fatalf("snapshot = (%v, %q), want (false, %q)", enabled, snapScript, script)
	}
}

func TestAwakeCommandSetupRecordedEnabledRejectedDisabled(t *testing.T) {
	restoreAwakeSeams(t)
	script, _ := newLoggingAwakeScript(t)
	c, _ := newAwakeCommandConsole(t, config.AwakeDisabled, "")
	awakeSetupFunc = func(cc *Console, instructions string) error {
		cc.Agent.Config.Awake = &config.AwakeConfig{State: config.AwakeEnabled, Script: script}
		return cc.Agent.Config.Save()
	}
	probeCalls := 0
	awakeProbeFunc = func(string) error {
		probeCalls++
		return errors.New("probe failed")
	}
	feedAwakeCommandStdin(t, "1\n")

	_, _, err := c.handleCommand("/awake")
	if err == nil || !strings.Contains(err.Error(), "did not record a usable script") || !strings.Contains(err.Error(), `must be "disabled"`) {
		t.Fatalf("err = %v, want did not record a usable script naming awake.state must be disabled", err)
	}
	if probeCalls != 0 {
		t.Fatalf("probe calls = %d, want 0", probeCalls)
	}
	loaded := loadAwakeTestConfig(t)
	if loaded.Awake.State != config.AwakeDisabled || loaded.Awake.Script != script {
		t.Fatalf("loaded awake = %q/%q, want %q/%q", loaded.Awake.State, loaded.Awake.Script, config.AwakeDisabled, script)
	}
	enabled, snapScript := c.awake.snapshot()
	if enabled || snapScript != script {
		t.Fatalf("snapshot = (%v, %q), want (false, %q)", enabled, snapScript, script)
	}
}

func TestAwakeCommandUsageArg(t *testing.T) {
	restoreAwakeSeams(t)
	script, _ := newLoggingAwakeScript(t)
	c, _ := newAwakeCommandConsole(t, config.AwakeDisabled, script)
	enabledBefore, scriptBefore := c.awake.snapshot()

	handled, exit, err := c.handleCommand("/awake please")
	if err == nil || !strings.Contains(err.Error(), "usage: /awake") {
		t.Fatalf("handled=%v exit=%v err=%v, want usage: /awake", handled, exit, err)
	}
	enabledAfter, scriptAfter := c.awake.snapshot()
	if enabledAfter != enabledBefore || scriptAfter != scriptBefore {
		t.Fatalf("snapshot changed: (%v, %q) -> (%v, %q)", enabledBefore, scriptBefore, enabledAfter, scriptAfter)
	}
}

func TestAwakeCommandEnableWhileJobRunning(t *testing.T) {
	restoreAwakeSeams(t)
	script, log := newLoggingAwakeScript(t)
	c, _ := newAwakeCommandConsole(t, config.AwakeDisabled, script)
	c.awake.jobStarted()
	t.Cleanup(func() { c.awake.jobFinished() })
	feedAwakeCommandStdin(t, "1\n")

	handled, exit, err := c.handleCommand("/awake")
	if err != nil || !handled || exit {
		t.Fatalf("handled=%v exit=%v err=%v, want handled nil error", handled, exit, err)
	}
	enabled, snapScript := c.awake.snapshot()
	if !enabled || snapScript != script {
		t.Fatalf("snapshot = (%v, %q), want (true, %q)", enabled, snapScript, script)
	}
	waitAwakeLogCount(t, log, "start\n", 2)
	assertAwakeLogCountStays(t, log, "stop\n", 1)
}

func TestAwakeCommandDeletedScriptSetupAppliesLive(t *testing.T) {
	restoreAwakeSeams(t)
	script, _ := newLoggingAwakeScript(t)
	c, _ := newAwakeCommandConsole(t, config.AwakeEnabled, script)
	if err := os.Remove(script); err != nil {
		t.Fatalf("remove script: %v", err)
	}
	newScript, _ := newLoggingAwakeScript(t)
	calls := 0
	awakeSetupFunc = func(cc *Console, instructions string) error {
		calls++
		cc.Agent.Config.Awake = &config.AwakeConfig{State: config.AwakeDisabled, Script: newScript}
		if err := cc.Agent.Config.Save(); err != nil {
			return err
		}
		path, err := config.ConfigPath()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var root map[string]json.RawMessage
		if err := json.Unmarshal(data, &root); err != nil {
			return err
		}
		root["awakeSentinel"] = json.RawMessage("123")
		out, err := json.MarshalIndent(root, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(path, append(out, '\n'), 0600)
	}
	feedAwakeCommandStdin(t, "1\n")

	handled, exit, err := c.handleCommand("/awake")
	if err != nil || !handled || exit {
		t.Fatalf("handled=%v exit=%v err=%v, want handled nil error", handled, exit, err)
	}
	if calls != 1 {
		t.Fatalf("setup calls = %d, want 1", calls)
	}
	enabled, snapScript := c.awake.snapshot()
	if !enabled || snapScript != newScript {
		t.Fatalf("snapshot = (%v, %q), want (true, %q)", enabled, snapScript, newScript)
	}
	path, err := config.ConfigPath()
	if err != nil {
		t.Fatalf("config.ConfigPath() error: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if !strings.Contains(string(raw), "awakeSentinel") {
		t.Fatalf("raw config lost awakeSentinel key: %s", raw)
	}
	// config.Load strict decoding rejects the unknown sentinel key, so
	// decode only the awake object from the raw file here.
	var decoded struct {
		Awake *config.AwakeConfig `json:"awake"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode raw config awake: %v", err)
	}
	if decoded.Awake == nil || decoded.Awake.State != config.AwakeEnabled || decoded.Awake.Script != newScript {
		t.Fatalf("loaded awake = %v, want %q/%q", decoded.Awake, config.AwakeEnabled, newScript)
	}
}

func TestAwakeCommandDeletedScriptSetupFailureLeavesDisabled(t *testing.T) {
	restoreAwakeSeams(t)
	script, _ := newLoggingAwakeScript(t)
	c, _ := newAwakeCommandConsole(t, config.AwakeEnabled, script)
	if err := os.Remove(script); err != nil {
		t.Fatalf("remove script: %v", err)
	}
	awakeSetupFunc = func(cc *Console, instructions string) error {
		return errors.New("model unavailable")
	}
	feedAwakeCommandStdin(t, "1\n")

	_, _, err := c.handleCommand("/awake")
	if err == nil || !strings.Contains(err.Error(), "sleep prevention setup failed") {
		t.Fatalf("err = %v, want sleep prevention setup failed", err)
	}
	loaded := loadAwakeTestConfig(t)
	if loaded.Awake.State != config.AwakeDisabled || loaded.Awake.Script != script {
		t.Fatalf("loaded awake = %q/%q, want %q/%q", loaded.Awake.State, loaded.Awake.Script, config.AwakeDisabled, script)
	}
	enabled, snapScript := c.awake.snapshot()
	if enabled || snapScript != script {
		t.Fatalf("snapshot = (%v, %q), want (false, %q)", enabled, snapScript, script)
	}
}

func TestAwakeCommandExistingNonExecutableNoSetup(t *testing.T) {
	restoreAwakeSeams(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "awake.log")
	script := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(script, []byte(loggingAwakeScriptBody(log)), 0644); err != nil {
		t.Fatalf("write non-executable script: %v", err)
	}
	if err := os.Chmod(script, 0644); err != nil {
		t.Fatalf("chmod non-executable script: %v", err)
	}
	c, _ := newAwakeCommandConsole(t, config.AwakeDisabled, script)
	setupCalls := 0
	awakeSetupFunc = func(cc *Console, instructions string) error {
		setupCalls++
		return nil
	}
	feedAwakeCommandStdin(t, "1\n")

	_, _, err := c.handleCommand("/awake")
	if err == nil || !strings.Contains(err.Error(), "failed verification") {
		t.Fatalf("err = %v, want failed verification", err)
	}
	if setupCalls != 0 {
		t.Fatalf("setup calls = %d, want 0", setupCalls)
	}
	loaded := loadAwakeTestConfig(t)
	if loaded.Awake.State != config.AwakeDisabled || loaded.Awake.Script != script {
		t.Fatalf("loaded awake = %q/%q, want %q/%q", loaded.Awake.State, loaded.Awake.Script, config.AwakeDisabled, script)
	}
	enabled, snapScript := c.awake.snapshot()
	if enabled || snapScript != script {
		t.Fatalf("snapshot = (%v, %q), want (false, %q)", enabled, snapScript, script)
	}
}

func TestAwakeSuspendAcquireBeginWithMissingScript(t *testing.T) {
	ctrl := newAwakeController(true, filepath.Join(t.TempDir(), "missing.sh"))
	ctrl.suspendAcquire()
	if err := ctrl.begin(); err != nil {
		t.Fatalf("begin after suspendAcquire: %v", err)
	}
	if err := ctrl.end(); err != nil {
		t.Fatalf("end after suspendAcquire: %v", err)
	}
}
