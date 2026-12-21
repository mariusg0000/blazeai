// main.go — BlazeAI application entry point.
// Parses CLI flags, bootstraps app home, loads config or runs first-run setup,
// and starts the console transport by default. Telegram is opt-in via CLI.
// Layer: application entry. Direct dependencies: internal/console,
// internal/runtime, internal/config, internal/session, internal/platform.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mariusg0000/blazeai/internal/atomicfile"
	"github.com/mariusg0000/blazeai/internal/buildinfo"
	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/console"
	"github.com/mariusg0000/blazeai/internal/daemons"
	"github.com/mariusg0000/blazeai/internal/headless"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/provider"
	"github.com/mariusg0000/blazeai/internal/runtime"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/telegram"
	"golang.org/x/term"
)

type resumeOptions struct {
	continueLastClean bool
	resumeLast        bool
}

func main() {
	// Prevent Ctrl+\ from sending SIGQUIT and killing the process.
	// In raw mode (at the prompt), Ctrl+\ is captured as input byte 0x1C.
	// In cooked mode (during interactive prompts), ignoring SIGQUIT prevents
	// an accidental Ctrl+\ from terminating the session.
	signal.Ignore(syscall.SIGQUIT)

	if len(os.Args) > 1 && os.Args[1] == "exec" {
		os.Exit(runExec(os.Args[2:]))
	}
	if len(os.Args) == 2 && (os.Args[1] == "--version" || os.Args[1] == "-version") {
		fmt.Printf("blazeai %s\n", buildinfo.Version)
		return
	}
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "blazeai: %s\n", err)
		os.Exit(1)
	}
}

// runExec runs the `blazeai exec` subcommand and returns the process exit code.
// WHAT: Standalone worker run with non-interactive startup: no first-run, no catalog sync.
// HOW: Errors print as `error: <message>` on stderr and exit 1; they never use the run() error path.
func runExec(args []string) int {
	parsed, err := headless.Parse(args)
	if err != nil {
		return execFail(err)
	}
	osType, err := platformOS()
	if err != nil {
		return execFail(fmt.Errorf("cannot detect OS: %w", err))
	}
	if err := platform.Bootstrap(); err != nil {
		return execFail(fmt.Errorf("cannot bootstrap app home: %w", err))
	}
	appHome, err := platform.AppHome()
	if err != nil {
		return execFail(fmt.Errorf("cannot resolve app home: %w", err))
	}
	if err := installMCPClient(appHome); err != nil {
		return execFail(err)
	}
	cfg, err := config.Load()
	if err != nil {
		return execFail(fmt.Errorf("cannot load config: %w", err))
	}
	promptsFS, builtinSkillsFS, err := prepareBuiltinAssets()
	if err != nil {
		return execFail(err)
	}
	prompt, err := headless.ReadPrompt(parsed.Positional, os.Stdin, term.IsTerminal(int(os.Stdin.Fd())))
	if err != nil {
		return execFail(err)
	}
	settings, err := headless.LoadSettings(cfg, appHome, parsed.Worker, parsed.WorkerSet)
	if err != nil {
		return execFail(err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	env := headless.Env{
		Cfg:       cfg,
		AppHome:   appHome,
		OS:        osType,
		PromptsFS: promptsFS,
		SkillsFS:  builtinSkillsFS,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
	}
	return headless.Execute(ctx, env, headless.Request{Args: parsed, Prompt: prompt, Settings: settings})
}

// execFail prints an exec error and returns the error exit code.
func execFail(err error) int {
	fmt.Fprintf(os.Stderr, "error: %s\n", err)
	return 1
}

// run bootstraps configuration, session, runtime, and the selected transport.
// Defaults to the console transport when no transport flag is given.
// Returns an error if any required startup step fails. No silent fallbacks.
//
// WHAT:  The main application startup sequence.
// WHY:   Wires all packages together and starts the chosen transport.
// HOW:   Bootstrap app home → detect OS → load/first-run config → transport.
// RETURNS: error if any startup step fails.
func run() error {
	continueFlag := flag.Bool("c", false, "continue last cleanly closed session (console only)")
	resumeFlag := flag.Bool("r", false, "resume most recent session, interrupted or clean (console only)")
	syncModelsFlag := flag.Bool("sync-models", false, "update the model adapter catalog and exit")
	authOpenAIFlag := flag.Bool("auth-openai", false, "authenticate ChatGPT OAuth and exit")
	telegramFlag := flag.String("telegram", "", "run Telegram bridge instance")
	daemonsFlag := flag.Bool("daemons", false, "run daemon scheduler")
	daemonFlag := flag.String("daemon", "", "run one daemon definition file once")
	flag.Parse()
	if err := validateDaemonFlagConflicts(flag.Args(), *daemonsFlag, *daemonFlag, *continueFlag, *resumeFlag, *telegramFlag, *syncModelsFlag, *authOpenAIFlag); err != nil {
		return err
	}
	isDaemonSingle := *daemonFlag != ""
	isDaemonScheduler := *daemonsFlag
	daemonMode := isDaemonSingle || isDaemonScheduler

	// Detect OS.
	osType, err := platformOS()
	if err != nil {
		return fmt.Errorf("cannot detect OS: %w", err)
	}

	// Bootstrap app home directories.
	if err := platform.Bootstrap(); err != nil {
		return fmt.Errorf("cannot bootstrap app home: %w", err)
	}
	appHome, err := platform.AppHome()
	if err != nil {
		return fmt.Errorf("cannot resolve app home: %w", err)
	}
	if err := installMCPClient(appHome); err != nil {
		return err
	}
	if !isDaemonSingle {
		changed, err := config.SyncModelCatalog(context.Background())
		if err != nil && (*syncModelsFlag || !errors.Is(err, config.ErrModelCatalogUnavailable)) {
			return err
		}
		if *syncModelsFlag {
			if changed {
				fmt.Print("Model adapter catalog updated\n")
			} else {
				fmt.Print("Using validated model adapter catalog\n")
			}
			return nil
		}
		if *authOpenAIFlag {
			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("cannot load config: %w", err)
			}
			return authenticateOpenAI(context.Background(), cfg, os.Stdout, provider.AuthenticateChatGPT)
		}
	}

	// Load config: daemon modes fail fast, never interactive first-run setup.
	var cfg *config.Config
	if daemonMode {
		cfg, err = config.Load()
		if err != nil {
			return fmt.Errorf("cannot load config: %w", err)
		}
	} else {
		cfg, err = loadRuntimeConfig()
		if err != nil {
			return err
		}
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if daemonMode {
		ctx, cancel = signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	} else {
		ctx, cancel = context.WithCancel(context.Background())
	}
	defer cancel()

	promptsFS, builtinSkillsFS, err := prepareBuiltinAssets()
	if err != nil {
		return err
	}

	if isDaemonSingle {
		absPath, err := filepath.Abs(*daemonFlag)
		if err != nil {
			return fmt.Errorf("cannot resolve daemon definition %q: %w", *daemonFlag, err)
		}
		if filepath.Ext(absPath) != ".md" {
			return fmt.Errorf("-daemon %q is not a .md daemon definition file", *daemonFlag)
		}
		def, err := daemons.ParseDefinition(absPath)
		if err != nil {
			return err
		}
		if err := def.ValidateModel(cfg); err != nil {
			return err
		}
		now := time.Now()
		tick := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), now.Minute(), 0, 0, now.Location())
		return daemons.RunOnce(ctx, cfg, osType, promptsFS, builtinSkillsFS, def, tick)
	}
	if isDaemonScheduler {
		return daemons.RunScheduler(ctx, cfg)
	}

	if *telegramFlag != "" {
		return telegram.Run(ctx, cfg, osType, promptsFS, builtinSkillsFS, *telegramFlag)
	}
	workDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("cannot get working directory: %w", err)
	}
	resume := resumeOptions{continueLastClean: *continueFlag, resumeLast: *resumeFlag}
	sess, err := openSession(workDir, resume)
	if err != nil {
		return err
	}
	if err := runConsole(ctx, cfg, sess, osType, promptsFS, builtinSkillsFS, workDir, resume); err != nil {
		return err
	}
	return nil
}

// validateDaemonFlagConflicts rejects mutually exclusive flag combinations.
// Runs for every mode, daemon or not. positional holds flag.Args() after parsing.
func validateDaemonFlagConflicts(positional []string, daemonsMode bool, daemonPath string, continueLast, resumeLast bool, telegramInstance string, syncModels, authOpenAI bool) error {
	if continueLast && resumeLast {
		return fmt.Errorf("-c and -r cannot be combined")
	}
	if syncModels && authOpenAI {
		return fmt.Errorf("-sync-models and -auth-openai cannot be combined")
	}
	for _, standalone := range []struct {
		name string
		on   bool
	}{{"sync-models", syncModels}, {"auth-openai", authOpenAI}} {
		if !standalone.on {
			continue
		}
		if len(positional) > 0 {
			return fmt.Errorf("-%s cannot be combined with positional arguments", standalone.name)
		}
		var others []string
		if daemonsMode {
			others = append(others, "-daemons")
		}
		if daemonPath != "" {
			others = append(others, "-daemon")
		}
		if continueLast {
			others = append(others, "-c")
		}
		if resumeLast {
			others = append(others, "-r")
		}
		if telegramInstance != "" {
			others = append(others, "-telegram")
		}
		if len(others) > 0 {
			return fmt.Errorf("-%s cannot be combined with %s", standalone.name, strings.Join(others, ", "))
		}
	}
	if !daemonsMode && daemonPath == "" {
		return nil
	}
	var conflicts []string
	if daemonsMode && daemonPath != "" {
		conflicts = append(conflicts, "-daemons and -daemon")
	}
	if continueLast {
		conflicts = append(conflicts, "-c")
	}
	if resumeLast {
		conflicts = append(conflicts, "-r")
	}
	if telegramInstance != "" {
		conflicts = append(conflicts, "-telegram")
	}
	if syncModels {
		conflicts = append(conflicts, "-sync-models")
	}
	if authOpenAI {
		conflicts = append(conflicts, "-auth-openai")
	}
	if len(conflicts) > 0 {
		if daemonsMode {
			return fmt.Errorf("-daemons cannot be combined with %s", strings.Join(conflicts, ", "))
		}
		return fmt.Errorf("-daemon cannot be combined with %s", strings.Join(conflicts, ", "))
	}
	return nil
}

func authenticateOpenAI(ctx context.Context, cfg *config.Config, output io.Writer, authenticate func(context.Context, io.Writer) (config.OAuthCredential, error)) error {
	target, err := chatGPTOAuthTarget(cfg)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(output, "For remote authorization, run this from the local workstation before opening the authorization URL:")
	_, _ = fmt.Fprintln(output, "ssh -L 1455:127.0.0.1:1455 user@host")
	credential, err := authenticate(ctx, output)
	if err != nil {
		return fmt.Errorf("cannot authenticate ChatGPT: %w", err)
	}
	if err := provider.InstallChatGPTOAuthCredential(cfg, target, credential); err != nil {
		return fmt.Errorf("cannot install ChatGPT OAuth provider: %w", err)
	}
	if err := cfg.Save(); err != nil {
		return fmt.Errorf("cannot save ChatGPT OAuth credential: %w", err)
	}
	_, _ = fmt.Fprintln(output, "ChatGPT OAuth credential saved.")
	return nil
}

// chatGPTOAuthTarget resolves the single ChatGPT OAuth account -auth-openai may update.
//
// WHAT:  Selects the account entry that receives the CLI credential.
// WHY:   The CLI flag cannot prompt, so an ambiguous set of accounts must fail
//
//	explicitly rather than silently picking one (no fallback).
//
// HOW:   No accounts keeps the historical default install; exactly one targets it;
//
//	several produce an error directing the user to /connect.
//
// RETURNS: string — account name; error when several accounts are configured.
func chatGPTOAuthTarget(cfg *config.Config) (string, error) {
	accounts := provider.ChatGPTOAuthAccounts(cfg)
	switch len(accounts) {
	case 0:
		return provider.ChatGPTOAuthProviderName, nil
	case 1:
		return accounts[0].Name, nil
	default:
		names := make([]string, len(accounts))
		for i, account := range accounts {
			names[i] = account.Name
		}
		return "", fmt.Errorf("multiple ChatGPT OAuth accounts are configured (%s); run /connect to choose an account", strings.Join(names, ", "))
	}
}

// loadRuntimeConfig loads the global config or runs first-run setup.
func loadRuntimeConfig() (*config.Config, error) {
	needs, err := config.NeedsFirstRun()
	if err != nil {
		return nil, fmt.Errorf("cannot check config: %w", err)
	}
	if needs {
		cfg, err := runFirstRun()
		if err != nil {
			return nil, fmt.Errorf("first-run setup failed: %w", err)
		}
		return cfg, nil
	}
	cfg, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("cannot load config: %w", err)
	}
	return cfg, nil
}

// openSession creates or resumes the session for the current work directory.
func openSession(workDir string, resume resumeOptions) (*session.Session, error) {
	switch {
	case resume.continueLastClean:
		sess, err := session.LastClean(workDir)
		if err != nil {
			return nil, fmt.Errorf("cannot continue session: %w", err)
		}
		fmt.Printf("Resuming session: %s\n", sess.Folder)
		return sess, nil
	case resume.resumeLast:
		sess, err := session.Last(workDir)
		if err != nil {
			return nil, fmt.Errorf("cannot resume session: %w", err)
		}
		fmt.Printf("Resuming session: %s\n", sess.Folder)
		return sess, nil
	default:
		return nil, nil
	}
}

// installMCPClient writes the embedded MCP client to <appHome>/scripts/mcp_client.py.
//
// WHAT: Overwrites the MCP client script with the binary's embedded copy.
// HOW:  Atomic replace with mode 0644, so the installed script always matches
// the running binary and a partial file is never visible. The scripts/ folder
// is created by platform.Bootstrap; a missing folder or a non-writable path is
// an error, never a silent skip.
// RETURNS: error wrapping the cause when the script cannot be written.
func installMCPClient(appHome string) error {
	path := filepath.Join(appHome, "scripts", "mcp_client.py")
	if err := atomicfile.Write(path, embeddedMCPClient, 0644); err != nil {
		return fmt.Errorf("cannot install MCP client: %w", err)
	}
	return nil
}

// prepareBuiltinAssets resolves the immutable embedded prompt and builtin skill filesystems.
// WHAT: Returns read-only embedded sub-filesystems for runtime asset access.
// HOW: Resolves both required roots without creating or modifying app-home asset directories.
func prepareBuiltinAssets() (fs.FS, fs.FS, error) {
	embeddedPromptFS, err := fs.Sub(embeddedPrompts, "prompts")
	if err != nil {
		return nil, nil, fmt.Errorf("cannot resolve embedded prompts: %w", err)
	}
	builtinSkillsFS, err := fs.Sub(embeddedBuiltinSkills, "skills")
	if err != nil {
		return nil, nil, fmt.Errorf("cannot resolve embedded builtin skills: %w", err)
	}
	return embeddedPromptFS, builtinSkillsFS, nil
}

// runConsole starts the console transport over a newly created runtime agent.
func runConsole(ctx context.Context, cfg *config.Config, sess *session.Session, osType platform.OS, promptsFS, builtinSkillsFS fs.FS, workDir string, resume resumeOptions) error {

	// Create agent and console.
	agent, err := runtime.NewAgent(cfg, sess, osType, promptsFS, builtinSkillsFS, workDir, nil, "console", cfg.Compaction.MaxContextTokens)
	if err != nil {
		return fmt.Errorf("cannot create agent: %w", err)
	}

	// On -c or -r resume, rebuild synthetic summary message from summary files.
	if (resume.continueLastClean || resume.resumeLast) && agent.Compactor != nil {
		if err := agent.Compactor.RebuildForResume(sess); err != nil {
			return fmt.Errorf("cannot rebuild summaries for resume: %w", err)
		}
	}

	cons := console.NewConsole(agent)
	agent.Handler = cons
	agent.StartUpdateCheck(ctx)
	if err := cons.Run(); err != nil {
		return fmt.Errorf("console error: %w", err)
	}
	return nil
}
