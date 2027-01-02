// main_test.go — tests for embedded startup asset resolution.
// Layer: application bootstrap. Dependencies: embedded filesystems.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/provider"
)

// TestPrepareBuiltinAssetsResolvesEmbeddedFiles verifies startup performs no seeding.
func TestPrepareBuiltinAssetsResolvesEmbeddedFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	prompts, _, err := prepareBuiltinAssets()
	if err != nil {
		t.Fatalf("prepareBuiltinAssets() error: %v", err)
	}
	toolDocs, err := fs.Glob(os.DirFS("prompts"), "tools/*.md")
	if err != nil {
		t.Fatalf("list tool descriptions: %v", err)
	}
	for _, name := range append([]string{"sysprompt.md"}, toolDocs...) {
		if _, err := fs.ReadFile(prompts, name); err != nil {
			t.Fatalf("read embedded prompt %s: %v", name, err)
		}
	}
	home, err := platform.AppHome()
	if err != nil {
		t.Fatalf("AppHome() error: %v", err)
	}
	for _, path := range []string{"prompts", "skills/skill-crud", "skills/blazeai-help-config", "skills/user-info-crud", "skills/telegram-bridge-crud", "skills/audit-manager"} {
		if _, err := os.Stat(filepath.Join(home, path)); !os.IsNotExist(err) {
			t.Errorf("prepareBuiltinAssets created %s, stat error=%v", path, err)
		}
	}

	t.Run("authenticateOpenAI success", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		if err := platform.Bootstrap(); err != nil {
			t.Fatalf("Bootstrap() error: %v", err)
		}
		cfg := config.Default()
		credential := config.OAuthCredential{AccessToken: "access-token", RefreshToken: "refresh-token"}
		var output bytes.Buffer
		err := authenticateOpenAI(context.Background(), cfg, &output, func(_ context.Context, _ io.Writer) (config.OAuthCredential, error) {
			return credential, nil
		})
		if err != nil {
			t.Fatalf("authenticateOpenAI() error: %v", err)
		}
		installed := cfg.ProviderByName(provider.ChatGPTOAuthProviderName)
		if installed == nil || installed.OAuth == nil {
			t.Fatal("ChatGPT OAuth provider was not installed")
		}
		if installed.OAuth.AccessToken != credential.AccessToken || installed.OAuth.RefreshToken != credential.RefreshToken {
			t.Fatalf("installed credential = %#v, want access/refresh tokens", installed.OAuth)
		}
		configHome, err := platform.AppHome()
		if err != nil {
			t.Fatalf("AppHome() error: %v", err)
		}
		persisted, err := os.ReadFile(filepath.Join(configHome, "config", "config.json"))
		if err != nil {
			t.Fatalf("read persisted config: %v", err)
		}
		persistedText := string(persisted)
		if !strings.Contains(persistedText, provider.ChatGPTOAuthProviderName) || !strings.Contains(persistedText, credential.AccessToken) || !strings.Contains(persistedText, credential.RefreshToken) {
			t.Fatalf("persisted config does not contain ChatGPT OAuth provider credential: %s", persistedText)
		}
		if !strings.Contains(output.String(), "ssh -L 1455:127.0.0.1:1455 user@host") || !strings.Contains(output.String(), "ChatGPT OAuth credential saved.") {
			t.Fatalf("output = %q, missing tunnel guidance or success message", output.String())
		}
	})

	t.Run("authenticateOpenAI authentication error", func(t *testing.T) {
		cfg := config.Default()
		err := authenticateOpenAI(context.Background(), cfg, &bytes.Buffer{}, func(_ context.Context, _ io.Writer) (config.OAuthCredential, error) {
			return config.OAuthCredential{}, fmt.Errorf("auth rejected")
		})
		if err == nil || !strings.HasPrefix(err.Error(), "cannot authenticate ChatGPT: auth rejected") {
			t.Fatalf("authenticateOpenAI() error = %v, want exact prefix", err)
		}
		if cfg.ProviderByName(provider.ChatGPTOAuthProviderName) != nil {
			t.Fatal("ChatGPT OAuth provider was installed after authentication failure")
		}
	})
}

// TestChatGPTOAuthTarget verifies R5/D: -auth-openai implicitly targets the sole
// account, keeps the historical install when none exists, and refuses to pick
// when several accounts are configured.
func TestChatGPTOAuthTarget(t *testing.T) {
	canonical := config.Provider{Name: provider.ChatGPTOAuthProviderName, Alias: provider.ChatGPTModelPrefix, AuthType: config.OAuthAuthType}
	sibling := config.Provider{Name: "codex02", Upstream: provider.ChatGPTOAuthProviderName, AuthType: config.OAuthAuthType}

	t.Run("none keeps default install", func(t *testing.T) {
		cfg := &config.Config{Providers: []config.Provider{{Name: "openrouter", Endpoint: "https://openrouter.ai/api/v1"}}}
		target, err := chatGPTOAuthTarget(cfg)
		if err != nil || target != provider.ChatGPTOAuthProviderName {
			t.Fatalf("chatGPTOAuthTarget() = %q, %v; want %q, nil", target, err, provider.ChatGPTOAuthProviderName)
		}
	})
	t.Run("one targets that account", func(t *testing.T) {
		cfg := &config.Config{Providers: []config.Provider{sibling}}
		target, err := chatGPTOAuthTarget(cfg)
		if err != nil || target != "codex02" {
			t.Fatalf("chatGPTOAuthTarget() = %q, %v; want codex02, nil", target, err)
		}
	})
	t.Run("several is an explicit error", func(t *testing.T) {
		cfg := &config.Config{Providers: []config.Provider{canonical, sibling}}
		_, err := chatGPTOAuthTarget(cfg)
		if err == nil {
			t.Fatal("chatGPTOAuthTarget() error = nil, want ambiguity error")
		}
		for _, want := range []string{provider.ChatGPTOAuthProviderName, "codex02", "run /connect"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q missing %q", err.Error(), want)
			}
		}
	})
}

// TestAuthenticateOpenAIAmbiguousAccountsFailsBeforeAuthenticating verifies R5/R8:
// the ambiguous -auth-openai path errors before any OAuth flow or credential install.
func TestAuthenticateOpenAIAmbiguousAccountsFailsBeforeAuthenticating(t *testing.T) {
	cfg := &config.Config{Providers: []config.Provider{
		{Name: provider.ChatGPTOAuthProviderName, Alias: provider.ChatGPTModelPrefix, AuthType: config.OAuthAuthType},
		{Name: "codex02", Upstream: provider.ChatGPTOAuthProviderName, AuthType: config.OAuthAuthType},
	}}
	called := false
	err := authenticateOpenAI(context.Background(), cfg, &bytes.Buffer{}, func(_ context.Context, _ io.Writer) (config.OAuthCredential, error) {
		called = true
		return config.OAuthCredential{AccessToken: "access", RefreshToken: "refresh"}, nil
	})
	if err == nil {
		t.Fatal("authenticateOpenAI() error = nil, want ambiguity error")
	}
	if called {
		t.Fatal("OAuth flow ran despite an ambiguous account target")
	}
	if !strings.Contains(err.Error(), "multiple ChatGPT OAuth accounts") {
		t.Fatalf("authenticateOpenAI() error = %q, want ambiguous-account error", err)
	}
}

// TestInstallMCPClientWritesEmbeddedScript verifies a fresh install writes the embedded bytes with mode 0644.
func TestInstallMCPClientWritesEmbeddedScript(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "scripts"), 0755); err != nil {
		t.Fatalf("MkdirAll() error: %v", err)
	}
	if err := installMCPClient(home); err != nil {
		t.Fatalf("installMCPClient() error: %v", err)
	}
	path := filepath.Join(home, "scripts", "mcp_client.py")
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read installed client: %v", err)
	}
	if !bytes.Equal(got, embeddedMCPClient) {
		t.Fatal("installed client bytes differ from embedded asset")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat installed client: %v", err)
	}
	if info.Mode().Perm() != 0644 {
		t.Fatalf("installed client mode = %v, want 0644", info.Mode().Perm())
	}
}

// TestInstallMCPClientReplacesStaleContent verifies an existing stale script is overwritten by the embedded bytes.
func TestInstallMCPClientReplacesStaleContent(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "scripts")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("MkdirAll() error: %v", err)
	}
	path := filepath.Join(dir, "mcp_client.py")
	if err := os.WriteFile(path, []byte("stale client\n"), 0600); err != nil {
		t.Fatalf("write stale client: %v", err)
	}
	if err := installMCPClient(home); err != nil {
		t.Fatalf("installMCPClient() error: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read installed client: %v", err)
	}
	if !bytes.Equal(got, embeddedMCPClient) {
		t.Fatal("stale client was not replaced by embedded bytes")
	}
}

// TestValidateDaemonFlagConflicts verifies parsed flag values (all flag forms) are validated in every mode.
func TestValidateDaemonFlagConflicts(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "no flags", args: nil},
		{name: "positional alone passes", args: []string{"extra"}},
		{name: "valid -c", args: []string{"-c"}},
		{name: "valid -r", args: []string{"-r"}},
		{name: "valid sync-models", args: []string{"-sync-models"}},
		{name: "valid --sync-models=true", args: []string{"--sync-models=true"}},
		{name: "valid auth-openai", args: []string{"-auth-openai"}},
		{name: "valid telegram", args: []string{"-telegram", "inst"}},
		{name: "valid daemons", args: []string{"-daemons"}},
		{name: "valid daemon", args: []string{"-daemon", "d.md"}},
		{name: "sync-models with positional", args: []string{"-sync-models", "extra"}, wantErr: "-sync-models cannot be combined with positional arguments"},
		{name: "--sync-models=true with positional", args: []string{"--sync-models=true", "extra"}, wantErr: "-sync-models cannot be combined with positional arguments"},
		{name: "auth-openai with positional", args: []string{"-auth-openai", "extra"}, wantErr: "-auth-openai cannot be combined with positional arguments"},
		{name: "--auth-openai=true with positional", args: []string{"--auth-openai=true", "extra"}, wantErr: "-auth-openai cannot be combined with positional arguments"},
		{name: "sync-models and auth-openai", args: []string{"-sync-models", "-auth-openai"}, wantErr: "-sync-models and -auth-openai cannot be combined"},
		{name: "sync-models and auth-openai equals forms", args: []string{"--sync-models=true", "--auth-openai=true"}, wantErr: "-sync-models and -auth-openai cannot be combined"},
		{name: "sync-models with daemons", args: []string{"-sync-models", "-daemons"}, wantErr: "-sync-models cannot be combined with -daemons"},
		{name: "sync-models with daemon", args: []string{"-sync-models", "-daemon", "d.md"}, wantErr: "-sync-models cannot be combined with -daemon"},
		{name: "auth-openai with daemons", args: []string{"-auth-openai", "-daemons"}, wantErr: "-auth-openai cannot be combined with -daemons"},
		{name: "auth-openai with daemon", args: []string{"-auth-openai", "-daemon", "d.md"}, wantErr: "-auth-openai cannot be combined with -daemon"},
		{name: "sync-models with -c", args: []string{"-sync-models", "-c"}, wantErr: "-sync-models cannot be combined with -c"},
		{name: "-c and -r together", args: []string{"-c", "-r"}, wantErr: "-c and -r cannot be combined"},
		{name: "-c=true and -r=true together", args: []string{"-c=true", "-r=true"}, wantErr: "-c and -r cannot be combined"},
		{name: "-c and -r with daemons", args: []string{"-daemons", "-c", "-r"}, wantErr: "-c and -r cannot be combined"},
		{name: "daemons and daemon", args: []string{"-daemons", "-daemon", "d.md"}, wantErr: "-daemons cannot be combined with -daemon"},
		{name: "daemons with -c", args: []string{"-daemons", "-c"}, wantErr: "-daemons cannot be combined with -c"},
		{name: "daemon with -r", args: []string{"-daemon", "d.md", "-r"}, wantErr: "-daemon cannot be combined with -r"},
		{name: "daemon with telegram", args: []string{"-daemon", "d.md", "-telegram", "inst"}, wantErr: "-daemon cannot be combined with -telegram"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			fs.SetOutput(io.Discard)
			continueFlag := fs.Bool("c", false, "")
			resumeFlag := fs.Bool("r", false, "")
			syncModelsFlag := fs.Bool("sync-models", false, "")
			authOpenAIFlag := fs.Bool("auth-openai", false, "")
			telegramFlag := fs.String("telegram", "", "")
			daemonsFlag := fs.Bool("daemons", false, "")
			daemonFlag := fs.String("daemon", "", "")
			if err := fs.Parse(tc.args); err != nil {
				t.Fatalf("Parse(%v) error: %v", tc.args, err)
			}
			err := validateDaemonFlagConflicts(fs.Args(), *daemonsFlag, *daemonFlag, *continueFlag, *resumeFlag, *telegramFlag, *syncModelsFlag, *authOpenAIFlag)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validateDaemonFlagConflicts(%v) error = %v, want nil", tc.args, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("validateDaemonFlagConflicts(%v) error = %v, want containing %q", tc.args, err, tc.wantErr)
			}
		})
	}
}

// TestInstallMCPClientFailsWhenScriptsIsFile verifies an unwritable scripts path returns an error.
func TestInstallMCPClientFailsWhenScriptsIsFile(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "scripts"), []byte("not a dir"), 0644); err != nil {
		t.Fatalf("write scripts file: %v", err)
	}
	err := installMCPClient(home)
	if err == nil {
		t.Fatal("installMCPClient() error = nil, want write error")
	}
	if !strings.HasPrefix(err.Error(), "cannot install MCP client: ") {
		t.Fatalf("installMCPClient() error = %q, want MCP client prefix", err)
	}
}
