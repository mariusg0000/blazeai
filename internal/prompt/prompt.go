// prompt.go — prompt assembly from embedded and disk sources on every LLM call.
// Rebuilds the runtime prompt part with explicit policy, context, and capability
// content before appending session history. Dynamic values are raw content;
// templates own all headings and delimiters.
// Replaces {VARIABLE_NAME} placeholders at build time.
// The conversation part (session message history) is appended after the runtime part.
// Layer: prompt construction. Dependencies: internal/skills, internal/platform.
package prompt

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/mariusg0000/blazeai/internal/helpers"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/skills"
	"github.com/mariusg0000/blazeai/internal/workerdef"
)

// maxPromptFileBytes caps disk files read through readFileOptional.
const maxPromptFileBytes = 1 << 20

// ErrUniversalPromptMissing is returned when the universal system prompt file does not exist.
var ErrUniversalPromptMissing = fmt.Errorf("universal system prompt missing")

// ErrTransportNameMissing is returned when the transport prompt name is not configured.
var ErrTransportNameMissing = fmt.Errorf("transport prompt name is required")

// ErrTransportPromptMissing is returned when the transport-specific prompt file does not exist.
var ErrTransportPromptMissing = fmt.Errorf("transport system prompt missing")

// ErrWorkDirMissing is returned when runtime prompt context has no work directory.
var ErrWorkDirMissing = fmt.Errorf("work directory is required")

// ErrOSInfoMissing is returned when runtime prompt context has no OS description.
var ErrOSInfoMissing = fmt.Errorf("OS info is required")

// ErrSkillDirOutsideSkill is returned when {SKILL_DIR} is referenced outside a skill body.
var ErrSkillDirOutsideSkill = fmt.Errorf("{SKILL_DIR} is only available in skill bodies")

// variablePattern matches {VARIABLE_NAME} placeholders in prompt and skill text.
var variablePattern = regexp.MustCompile(`\{([A-Z_][A-Z0-9_]*)\}`)

// Builder assembles the full prompt from embedded prompt assets and disk project context.
//
// WHAT:  Holds configuration for prompt building and assembles prompts on every LLM call.
// WHY:   The prompt is rebuilt fresh from disk every time per spec — nothing is reused.
// PARAMS: PromptsFS — embedded read-only filesystem containing sysprompt and transport templates;
//
//	BuiltinSkillsFS — embedded read-only filesystem containing builtin skills;
//	WorkDir — current work folder for project directives (AGENTS.md, else CLAUDE.md) and disk skill discovery;
//	OS — the detected operating system injected as {OS};
//	OSInfo — human-readable OS description injected as {OS_INFO};
//	TransportName — required transport prompt selector for prompts/transport.<name>.md;
//	Worker — renders the embedded worker prompt (prompts/worker.md) instead of the main prompt;
//	Request — worker task text substituted for {REQUEST} in worker mode;
//	Rules — profile rules substituted for {PROFILE_RULES} in worker mode (trimmed, template variables expanded);
//	WorkerSkills — stored resolved skill ids for worker children, rendered in [SKILLS] in stored order (empty renders empty under the template heading);
//	HelperLookup — binary lookup function for helper detection (injectable for tests);
//	Session — current session for {SESSION_DIR}; Folder is snapshotted once at Build/BuildRuntimePart entry (see sessionFolder) so one build never mixes pre/post-AutoName values; nil or empty Folder renders NULL;
//	SkillCatalogURL — configured skill catalog URL injected as {SKILL_CATALOG_URL}; empty renders NULL;
//	ActOnOpinion — when true, the last final opinion gets opinion-marker-act.md instead of opinion-marker-final.md.
//
// Dynamic template values are raw content only; templates own headings and delimiters.
type Builder struct {
	PromptsFS       fs.FS
	BuiltinSkillsFS fs.FS
	WorkDir         string
	OS              platform.OS
	OSInfo          string
	TransportName   string
	Worker          bool
	Request         string
	Rules           string
	WorkerSkills    []string
	HelperLookup    helpers.LookupFunc
	Session         *session.Session
	SkillCatalogURL string
	// ActOnOpinion is set by the caller for one turn/call only; Builder has
	// no locking, so callers serialize use, like Session.
	ActOnOpinion bool

	// sessionFolder/sessionFolderSet hold the per-build Folder snapshot taken
	// once at Build/BuildRuntimePart entry. session.Session has no mutex, so
	// the snapshot reduces live reads to a single read per build; that one
	// read can still race a concurrent AutoName write (documented remaining
	// race; full synchronization is out of scope). Unset = direct injection
	// calls read Session.Folder live.
	sessionFolder    string
	sessionFolderSet bool
}

// sessionFolderValue returns the snapshot Folder when set, else the live Session Folder.
func (b *Builder) sessionFolderValue() string {
	if b.sessionFolderSet {
		return b.sessionFolder
	}
	if b.Session == nil {
		return ""
	}
	return b.Session.Folder
}

// injectVariables replaces known variable placeholders in text with resolved values.
// Non-skill context: an unescaped {SKILL_DIR} is an error (ErrSkillDirOutsideSkill).
func (b *Builder) injectVariables(text string) (string, error) {
	return b.injectTemplateVariables(text, nil, "", false)
}

// injectVariablesForSkill replaces known placeholders with optional SKILL_DIR resolution.
// Skill context: empty skillDir (builtin skills) substitutes "" for {SKILL_DIR}.
func (b *Builder) injectVariablesForSkill(text, skillDir string) (string, error) {
	return b.injectTemplateVariables(text, nil, skillDir, true)
}

// injectTemplateVariables replaces built-in and template-specific placeholders in text.
// Escaped braces and brackets remain literal in the rendered prompt text.
func (b *Builder) injectTemplateVariables(text string, extra map[string]string, skillDir string, skillContext bool) (string, error) {
	home, err := platform.AppHome()
	if err != nil {
		return "", err
	}
	const (
		leftBraceEscape    = "__BLAZEAI_ESC_LBRACE__"
		rightBraceEscape   = "__BLAZEAI_ESC_RBRACE__"
		leftBracketEscape  = "__BLAZEAI_ESC_LBRACKET__"
		rightBracketEscape = "__BLAZEAI_ESC_RBRACKET__"
	)
	text = strings.NewReplacer(
		`\{`, leftBraceEscape,
		`\}`, rightBraceEscape,
		`\[`, leftBracketEscape,
		`\]`, rightBracketEscape,
	).Replace(text)
	if !skillContext && strings.Contains(text, "{SKILL_DIR}") {
		return "", ErrSkillDirOutsideSkill
	}
	projectDir := ""
	if strings.Contains(text, "{PROJECT_SKILLS_DIR}") || strings.Contains(text, "{PROJECT_STORAGE_DIR}") {
		projectDir, err = platform.ProjectDir(b.WorkDir)
		if err != nil {
			return "", err
		}
	}
	result := variablePattern.ReplaceAllStringFunc(text, func(match string) string {
		name := match[1 : len(match)-1]
		if extra != nil {
			if value, ok := extra[name]; ok {
				return value
			}
		}
		switch name {
		case "APP_HOME":
			if home == "" {
				return "NULL"
			}
			return home
		case "GLOBAL_SKILLS_DIR":
			return filepath.Join(home, "skills")
		case "PROJECT_SKILLS_DIR":
			return filepath.Join(projectDir, "skills")
		case "PROJECT_STORAGE_DIR":
			return projectDir
		case "WORK_DIR":
			if b.WorkDir == "" {
				return "NULL"
			}
			return b.WorkDir
		case "SESSION_DIR":
			if folder := b.sessionFolderValue(); folder != "" {
				return folder
			}
			return "NULL"
		case "SKILL_CATALOG_URL":
			if b.SkillCatalogURL == "" {
				return "NULL"
			}
			return b.SkillCatalogURL
		case "OS_INFO":
			return b.OSInfo
		case "OS":
			return string(b.OS)
		case "TRANSPORT_PROMPT":
			return match
		case "SKILL_DIR":
			if skillDir != "" {
				return skillDir
			}
			return ""
		default:
			return match
		}
	})
	result = strings.NewReplacer(
		leftBraceEscape, `{`,
		rightBraceEscape, `}`,
		leftBracketEscape, `[`,
		rightBracketEscape, `]`,
	).Replace(result)
	return result, nil
}

// readFileRequiredFS reads a file from an fs.FS. Missing files return the given error.
func readFileRequiredFS(fsys fs.FS, name string, missingErr error) (string, error) {
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", missingErr
		}
		return "", fmt.Errorf("cannot read %s: %w", name, err)
	}
	return string(data), nil
}

// readFileOptional reads a file from disk. Missing files return empty string.
// Symlinks, non-regular files, and files over maxPromptFileBytes are errors.
func readFileOptional(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return "", fmt.Errorf("cannot read %s: not a regular file", path)
		}
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("cannot read %s: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("cannot read %s: not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPromptFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", path, err)
	}
	if len(data) > maxPromptFileBytes {
		return "", fmt.Errorf("cannot read %s: file exceeds %d bytes limit", path, maxPromptFileBytes)
	}
	return string(data), nil
}

// readProjectDirectives returns the project directives file content from dir.
// WHAT: Selects AGENTS.md when it exists in dir, otherwise CLAUDE.md; returns empty string when neither exists.
// HOW: Exact, case-sensitive names. Selection is by Lstat existence, so a
// blank AGENTS.md yields empty directives and never falls back. Symlinks,
// non-regular files, and oversize files error via readFileOptional.
// Lstat errors other than not-exist are fatal.
func readProjectDirectives(dir string) (string, error) {
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		path := filepath.Join(dir, name)
		if _, err := os.Lstat(path); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return "", fmt.Errorf("cannot inspect %s: %w", path, err)
		}
		return readFileOptional(path)
	}
	return "", nil
}

// buildSkillsSection assembles the loadable skill name list.
// Empty disk skills that could not be parsed are surfaced as compatibility
// diagnostics so the LLM sees the file path and can load skill-crud for
// remediation. Fatal discovery errors are still propagated.
func (b *Builder) buildSkillsSection() (string, error) {
	discovered, diags, err := skills.DiscoverAll(b.WorkDir, b.BuiltinSkillsFS)
	if err != nil {
		return "", fmt.Errorf("skills discovery: %w", err)
	}

	var section strings.Builder

	// Surface compatibility diagnostics first, before any valid skills.
	// Exception: the [SKILL COMPATIBILITY DIAGNOSTICS] heading is generated here (conditional; cannot live in the static template).
	if len(diags) > 0 {
		section.WriteString("\n[SKILL COMPATIBILITY DIAGNOSTICS]\n\n")
		section.WriteString("Unparseable legacy skills found. Use `load_skill skill-crud` to fix them.\n\n")
		for _, d := range diags {
			section.WriteString(fmt.Sprintf("- %s: %s\n", d.Path, d.Err))
		}
		section.WriteString("\n")
	}

	if len(discovered) == 0 {
		if section.Len() > 0 {
			return section.String(), nil
		}
		return "", nil
	}

	// Available loadable skills listed by name only; the template owns the heading.
	for _, id := range skills.SortedNames(discovered) {
		displayName := displaySkillName(id)
		section.WriteString(fmt.Sprintf("- %s\n", displayName))
	}
	return section.String(), nil
}

// buildWorkersSection assembles the available named worker definition list.
// The template owns the [WORKERS — …] heading, as for skills (buildSkillsSection).
// Returns "" when the workers directory is missing, empty, or has no valid definitions.
func (b *Builder) buildWorkersSection() (string, error) {
	appHome, err := platform.AppHome()
	if err != nil {
		return "", err
	}
	names, err := workerdef.List(appHome)
	if err != nil {
		return "", err
	}
	if len(names) == 0 {
		return "", nil
	}
	var section strings.Builder
	for _, name := range names {
		section.WriteString(fmt.Sprintf("- %s\n", name))
	}
	return section.String(), nil
}

// displaySkillName strips builtin/ and global/ scope prefixes for prompt display.
func displaySkillName(id string) string {
	return strings.TrimPrefix(strings.TrimPrefix(id, "builtin/"), "global/")
}

// buildWorkerSkillsSection renders stored worker skill ids as the [SKILLS] section value.
// WHAT: Empty ids render "" (the template [SKILLS] heading still renders empty); otherwise each display-name line (displaySkillName, as in the main [SKILLS] list) plus body (RenderSkillBody, {SKILL_DIR} expanded), blank-line separated, trailing blank line; the template owns the [SKILLS] heading. Stored ids stay canonical; only the rendered line is display form.
// HOW: Discovers skills fresh on every call and looks up stored ids; an undiscoverable id is an error naming it. Inserted text is substituted verbatim via template values, never rescanned.
func (b *Builder) buildWorkerSkillsSection() (string, error) {
	if len(b.WorkerSkills) == 0 {
		return "", nil
	}
	discovered, _, err := skills.DiscoverAll(b.WorkDir, b.BuiltinSkillsFS)
	if err != nil {
		return "", fmt.Errorf("skills discovery: %w", err)
	}
	entries := make([]string, 0, len(b.WorkerSkills))
	for _, id := range b.WorkerSkills {
		skill, ok := discovered[id]
		if !ok {
			return "", fmt.Errorf("skill %q of this worker no longer exists", id)
		}
		body, err := b.RenderSkillBody(skill)
		if err != nil {
			return "", err
		}
		entries = append(entries, displaySkillName(id)+"\n"+body)
	}
	return strings.Join(entries, "\n\n") + "\n\n", nil
}

// RenderSkillBody expands variables in a parsed skill body for tool loading.
func (b *Builder) RenderSkillBody(skill *skills.Skill) (string, error) {
	if skill == nil {
		return "", fmt.Errorf("skill is nil")
	}
	body, err := b.injectVariablesForSkill(skill.Body, skill.Dir)
	if err != nil {
		return "", fmt.Errorf("render skill body: %w", err)
	}
	return body, nil
}

// buildHostHelpersSection assembles the host helpers data from live detection.
// Returns raw comma-joined installed helper names for injection into the prompt template;
// templates own the installed label.
func (b *Builder) buildHostHelpersSection(statuses []helpers.Status) string {
	available := helpers.Available(statuses)
	names := make([]string, len(available))
	for i, s := range available {
		names[i] = s.Name
	}
	return strings.Join(names, ", ")
}

// splitUserInfoSections splits user-info.md content at exact [USER INFO] /
// [USER RULES] marker lines (trimmed line equality). Content before the first
// marker is ignored; a repeated marker continues that section.
func splitUserInfoSections(content string) (info, rules string) {
	var infoLines, rulesLines []string
	section := ""
	for _, line := range strings.Split(content, "\n") {
		switch strings.TrimSpace(line) {
		case "[USER INFO]":
			section = "info"
			continue
		case "[USER RULES]":
			section = "rules"
			continue
		}
		switch section {
		case "info":
			infoLines = append(infoLines, line)
		case "rules":
			rulesLines = append(rulesLines, line)
		}
	}
	return strings.Join(infoLines, "\n"), strings.Join(rulesLines, "\n")
}

// BuildRuntimePart assembles the runtime prompt part from all disk sources.
// Dynamic values are raw content; templates own headings.
// Main prompts also include optional user information; child prompts
// deliberately do not inspect that app-home source.
func (b *Builder) BuildRuntimePart() (string, error) {
	if b == nil {
		return "", fmt.Errorf("prompt builder is nil")
	}
	if !b.sessionFolderSet {
		// Snapshot Folder once for this build on a copy; receiver stays live-read for direct injection.
		c := *b
		if c.Session != nil {
			c.sessionFolder = c.Session.Folder
		}
		c.sessionFolderSet = true
		return c.BuildRuntimePart()
	}
	if strings.TrimSpace(b.WorkDir) == "" {
		return "", ErrWorkDirMissing
	}
	if strings.TrimSpace(b.OSInfo) == "" {
		return "", ErrOSInfoMissing
	}
	// 1. Universal system prompt (required): worker.md in worker mode, sysprompt.md otherwise.
	worker := b.Worker
	systemPromptName := "sysprompt.md"
	if worker {
		systemPromptName = "worker.md"
	}
	universal, err := readFileRequiredFS(b.PromptsFS, systemPromptName, ErrUniversalPromptMissing)
	if err != nil {
		return "", err
	}

	// 2. Transport-specific prompt (required for the main runtime only).
	transportPrompt := ""
	if !worker {
		transportName := strings.TrimSpace(b.TransportName)
		if transportName == "" {
			return "", ErrTransportNameMissing
		}
		transportPromptName := fmt.Sprintf("transport.%s.md", transportName)
		transportPrompt, err = readFileRequiredFS(b.PromptsFS, transportPromptName, ErrTransportPromptMissing)
		if err != nil {
			return "", err
		}
	}

	// 3. Host helpers (optional).
	lookup := b.HelperLookup
	if lookup == nil {
		lookup = helpers.DefaultLookup()
	}
	helperStatuses := helpers.Detect(lookup)
	helperAvailable := b.buildHostHelpersSection(helperStatuses)

	// 4. Skills section (optional, includes project-scoped).
	skillsAvailable := ""
	if !worker {
		skillsAvailable, err = b.buildSkillsSection()
		if err != nil {
			return "", err
		}
	}

	// 4a. Workers section (optional, main prompt only).
	workersAvailable := ""
	if !worker {
		workersAvailable, err = b.buildWorkersSection()
		if err != nil {
			return "", err
		}
	}

	// 4b. Worker profile rules (worker prompt only): expand template variables in the raw definition body.
	profileRules := strings.TrimSpace(b.Rules)
	if worker {
		profileRules, err = b.injectTemplateVariables(profileRules, map[string]string{
			"HOST_HELPERS_AVAILABLE": helperAvailable,
		}, "", false)
		if err != nil {
			return "", err
		}
	}

	// 4c. Worker skills section (optional): stored ids only, rebuilt from disk on every call.
	workerSkills := ""
	if worker {
		workerSkills, err = b.buildWorkerSkillsSection()
		if err != nil {
			return "", err
		}
	}

	// 5. Project directives from work folder (optional): AGENTS.md if it exists, else CLAUDE.md.
	// Only the selected file is injected; a blank selected file injects nothing.
	agents := ""
	if !worker {
		agents, err = readProjectDirectives(b.WorkDir)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(agents) != "" {
			agents, err = b.injectVariables(agents)
			if err != nil {
				return "", err
			}
		} else {
			agents = ""
		}
	}

	// 6. Main-runtime user information (optional), split by section.
	userInfo := ""
	userRules := ""
	if !worker {
		appHome, err := platform.AppHome()
		if err != nil {
			return "", err
		}

		userInfoContent, err := readFileOptional(filepath.Join(appHome, "user", "user-info.md"))
		if err != nil {
			return "", err
		}
		infoPart, rulesPart := splitUserInfoSections(userInfoContent)
		userInfo = strings.TrimSpace(infoPart)
		userRules = strings.TrimSpace(rulesPart)
	}

	templateValues := map[string]string{
		"HOST_HELPERS_AVAILABLE": helperAvailable,
		"SKILLS_AVAILABLE":       skillsAvailable,
		"WORKERS_AVAILABLE":      workersAvailable,
		"OS":                     string(b.OS),
		"TRANSPORT_NAME":         strings.TrimSpace(b.TransportName),
		"AGENTS_CONTENT":         agents,
		"USER_INFO":              userInfo,
		"USER_RULES":             userRules,
		"REQUEST":                strings.TrimSpace(b.Request),
		"PROFILE_RULES":          profileRules,
		"WORKER_SKILLS":          workerSkills,
	}
	transportPrompt, err = b.injectTemplateVariables(transportPrompt, templateValues, "", false)
	if err != nil {
		return "", err
	}
	templateValues["TRANSPORT_PROMPT"] = strings.TrimSpace(transportPrompt)

	rendered, err := b.injectTemplateVariables(universal, templateValues, "", false)
	if err != nil {
		return "", err
	}
	return rendered, nil
}

// BuildAdvisorSystem assembles the advisor system prompt from the embedded advisor template.
//
// WHAT: Joins advisor-system.md, the main assistant tool names, the runtime context,
// optional project directives and user rules, and the response language lines.
// HOW: Directives go through readProjectDirectives + injectVariables and user rules through
// splitUserInfoSections, as in BuildRuntimePart steps 5-6. No skills, workers, transport
// prompt, or main/worker system prompt is included.
func (b *Builder) BuildAdvisorSystem(toolNames string) (string, error) {
	if b == nil {
		return "", fmt.Errorf("prompt builder is nil")
	}
	advisor, err := readFileRequiredFS(b.PromptsFS, "advisor-system.md", fmt.Errorf("advisor system prompt missing"))
	if err != nil {
		return "", err
	}
	sections := []string{
		strings.TrimSpace(advisor),
		"MAIN ASSISTANT TOOLS: " + toolNames,
	}
	appHome, err := platform.AppHome()
	if err != nil {
		return "", err
	}
	sections = append(sections, "[RUNTIME CONTEXT]\nos: `"+b.OSInfo+"` (`"+string(b.OS)+"`)\nwork_dir: `"+b.WorkDir+"`\napp_home: `"+appHome+"`")
	agents, err := readProjectDirectives(b.WorkDir)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(agents) != "" {
		agents, err = b.injectVariables(agents)
		if err != nil {
			return "", err
		}
		if trimmed := strings.TrimSpace(agents); trimmed != "" {
			sections = append(sections, "[PROJECT DIRECTIVES]\n"+trimmed)
		}
	}
	userInfoContent, err := readFileOptional(filepath.Join(appHome, "user", "user-info.md"))
	if err != nil {
		return "", err
	}
	_, rulesPart := splitUserInfoSections(userInfoContent)
	if rules := strings.TrimSpace(rulesPart); rules != "" {
		sections = append(sections, "[USER RULES]\n"+rules)
	}
	sections = append(sections, "RESPONSE LANGUAGE:\nWrite the opinion in the language of the conversation, unless the user explicitly asked for another language.")
	return strings.Join(sections, "\n\n"), nil
}

// Build assembles the full prompt: runtime part + conversation part from the session.
// A nil builder or nil session is an explicit error, never a panic.
func (b *Builder) Build(sess *session.Session) ([]session.Message, error) {
	if b == nil {
		return nil, fmt.Errorf("prompt builder is nil")
	}
	if sess == nil {
		return nil, fmt.Errorf("session is nil")
	}
	// Snapshot sess.Folder exactly once at entry on a copy (see Builder.sessionFolder).
	c := *b
	c.Session = sess
	c.sessionFolder = sess.Folder
	c.sessionFolderSet = true
	runtimePart, err := c.BuildRuntimePart()
	if err != nil {
		return nil, err
	}

	messages := make([]session.Message, 0, len(sess.Messages)+1)
	messages = append(messages, session.Message{
		Role:    "system",
		Content: runtimePart,
	})
	projected, err := c.projectOpinions(sess.Messages)
	if err != nil {
		return nil, err
	}
	messages = append(messages, projected...)

	return messages, nil
}

// projectOpinions copies session messages and prefixes each stored opinion with its marker.
//
// WHAT: A followup opinion with no later final opinion gets opinion-marker-first.md;
// otherwise, when ActOnOpinion is set, the last final opinion gets
// opinion-marker-act.md; every other opinion gets opinion-marker-final.md.
// Stored messages stay raw.
// HOW: Markers are read required from PromptsFS only when a string opinion exists;
// non-string content and nil marks pass through unchanged.
func (b *Builder) projectOpinions(msgs []session.Message) ([]session.Message, error) {
	projected := make([]session.Message, len(msgs))
	copy(projected, msgs)
	lastFinal := -1
	for i, m := range projected {
		if m.Opinion != nil && m.Opinion.Final {
			lastFinal = i
		}
	}
	markers := map[string]string{}
	marker := func(name string) (string, error) {
		if text, ok := markers[name]; ok {
			return text, nil
		}
		text, err := readFileRequiredFS(b.PromptsFS, name, fmt.Errorf("opinion marker prompt missing: %s", name))
		if err != nil {
			return "", err
		}
		markers[name] = text
		return text, nil
	}
	for i := range projected {
		opinion := projected[i].Opinion
		if opinion == nil {
			continue
		}
		text, ok := projected[i].Content.(string)
		if !ok {
			continue
		}
		name := "opinion-marker-final.md"
		if opinion.Followup && lastFinal <= i {
			name = "opinion-marker-first.md"
		} else if b.ActOnOpinion && opinion.Final && i == lastFinal {
			name = "opinion-marker-act.md"
		}
		markerText, err := marker(name)
		if err != nil {
			return nil, err
		}
		projected[i].Content = strings.TrimSpace(markerText) + "\n\n" + text
	}
	return projected, nil
}
