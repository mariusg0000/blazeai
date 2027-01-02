# Specifications

Progress legend: `[ ]` planned; `[~]` partial; `[X]` implemented and verified; `[P]` postponed. Only `[X]` sections describe current behavior.

## catalog

- [X] [catalog/catalog.md](catalog/catalog.md) — Remote model adapter catalog: dependency for catalog models, offline startup, schema, sync, validated cache, resolution, and the add-model procedure.
  Keywords: catalog, adapters, models, remote, cache, sync, schema, endpoints, resolution, validation

## console

- [~] [console/console.md](console/console.md) — Console transport: raw-mode line editor, commands, shortcuts, terminal title, pinned status bar, rendering, session resume, and secure prompts.
- [ ] [console/sleep-prevention.md](console/sleep-prevention.md) — Console sleep prevention hook, enabled state, and activity-owned inhibitor lifetime.
  Keywords: awake, sleep, suspend, inhibitor, hook, script, background, jobs, console, enabled
  Keywords: console, terminal, lineeditor, statusbar, shortcuts, commands, rendering, sudo, resume, title

## daemons

- [X] [daemons/daemons.md](daemons/daemons.md) — Scheduled headless runs: definition files, cron subset, scheduler, single run, persistence modes, run logs.
  Keywords: daemons, scheduler, cron, headless, definitions, frontmatter, timeout, persistence, logs, systemd

## platform

- [~] [platform/architecture.md](platform/architecture.md) — Entrypoints, startup order, packages, dependency rules, dataflow, build, versioning, and release packaging.
  Keywords: architecture, startup, packages, dependencies, dataflow, transports, flags, build, versioning, release
- [X] [platform/atomic-writes.md](platform/atomic-writes.md) — Atomic temp-file write helper and the state files that use it.
  Keywords: atomic, write, rename, fsync, persistence, tempfile, permissions, durability, state, crash
- [~] [platform/config.md](platform/config.md) — App home bootstrap, config files, validation, first-run setup, OAuth authorization command.
  Keywords: config, bootstrap, apphome, validation, firstrun, providers, adapters, default_model, oauth, project
- [X] [platform/linux-only.md](platform/linux-only.md) — Linux-only runtime, shell chain, build and release targets.
  Keywords: linux, platform, shell, detection, release, targets, bash, osinfo, unsupported, archives

## prompts

- [X] [prompts/prompts.md](prompts/prompts.md) — Per-call prompt assembly from embedded templates, raw injection, variables, helpers, behavioral rules.
  Keywords: prompts, templates, assembly, variables, injection, helpers, sysprompt, worker, directives, debug
- [X] [prompts/skills.md](prompts/skills.md) — Plain-text skills: format, scopes, discovery, load_skill, deterministic skill suggestion, worker skills, skill-based specialized sub-agents, builtin skills, MCP skills, connector skills.
  Keywords: skills, loadskill, builtin, discovery, scopes, naming, connector, mcp, project, suggestion
- [X] [prompts/user-info.md](prompts/user-info.md) — User info file with facts and rules injected into the main prompt, and its authoring skill.
  Keywords: userinfo, rules, facts, personalization, markers, injection, explicit, memory, preferences, skill

## providers

- [X] [providers/aliases.md](providers/aliases.md) — Multi-account upstream normalization, display aliases, adapter resolution, OAuth account targeting.
  Keywords: aliases, upstream, accounts, providers, prefix, resolution, oauth, multiaccount, identity, telegram
- [X] [providers/anthropic.md](providers/anthropic.md) — Native Anthropic Messages: adapter contract, lowering, streaming, immutable replay, usage.
  Keywords: anthropic, messages, replay, thinking, signatures, tooluse, streaming, usage, cache, maxtokens
- [X] [providers/connect.md](providers/connect.md) — `/connect` flow for catalog, custom, and local model servers, with probing and verification.
  Keywords: connect, local, server, ollama, llamacpp, onboarding, firstrun, capabilities, context, verification
- [X] [providers/model-roles.md](providers/model-roles.md) — Main and compaction model, worker inheritance from the manual pair, and worker overrides.
  Keywords: default_model, worker_model, worker_reasoning, model, worker, compaction, client, inheritance, reasoning, configuration
- [X] [providers/reasoning-levels.md](providers/reasoning-levels.md) — Declared reasoning levels, saved console pairs, cycling, and provider wire mapping.
  Keywords: reasoning, levels, effort, cycling, models, declaration, console, wire, dialects, reset
- [X] [providers/timeouts.md](providers/timeouts.md) — Per-adapter idle timeout for slow self-hosted models.
  Keywords: timeouts, idle, adapter, selfhosted, header, stream, countdown, firstrun, llamacpp, latency
- [X] [providers/usage.md](providers/usage.md) — Provider clients, shared streaming and retry, OpenAI Chat and Responses, Google, OAuth flow, usage normalization.
  Keywords: provider, client, streaming, retry, sse, chat, responses, google, oauth, usage

## runtime

- [X] [runtime/auto-update.md](runtime/auto-update.md) — Background startup update check: release cascade, version gate, verified install, 24-hour throttle, soft failure notice.
  Keywords: auto-update, releases, github, cascade, version, checksum, throttle, startup, goroutine, notices
- [X] [runtime/background-jobs.md](runtime/background-jobs.md) — Background shell and worker jobs: launch, notifications, wake turns, jobs tool, console lanes, Telegram delivery.
  Keywords: background, jobs, notifications, wake, kill, shell, worker, lanes, concurrency, statusbar
- [X] [runtime/core.md](runtime/core.md) — Main agent turn loop, explicit sudo approval, secret input, model switching, handler contract.
  Keywords: runtime, turn, agent, loop, sudo, secrets, dispatch, handler, abort, models
- [X] [runtime/exec.md](runtime/exec.md) — `blazeai exec` standalone worker runs for external orchestrators: worker definitions, skills, resume, stdout result block, progress, exit codes.
  Keywords: exec, cli, headless, profiles, rules, worker, resume, stdout, progress, orchestrator
- [X] [runtime/second-opinion.md](runtime/second-opinion.md) — Console `/so` second opinion: advisor model reviews the last exchange, may request a read-only followup from the main assistant, stores a binding final opinion in the session, and the main assistant then visibly acts on it.
  Keywords: advisor, second-opinion, opinion, slash, followup, marker, review, binding, console, exchange
- [X] [runtime/worker.md](runtime/worker.md) — Worker delegation tool, skill-based specialized sub-agents, sub-sessions, turn budget, completion protocol, memory files.
  Keywords: worker, delegation, specialization, skills, subsession, resume, budget, memory, report, followup

## sessions

- [X] [sessions/compaction.md](sessions/compaction.md) — Rolling summary compaction: trigger, flow, output contract, size handling, storage, resume, loaded skills.
  Keywords: compaction, summary, trigger, threshold, plan, oversize, resume, skills, headings, prompts
- [X] [sessions/context-limits.md](sessions/context-limits.md) — Context estimate, context marker, output bounds and spill files.
  Keywords: context, estimate, marker, limits, spill, output, threshold, tokens, readfile, bounds
- [X] [sessions/notes.md](sessions/notes.md) — Worker session notes file and its index in the summary block.
  Keywords: notes, appendnote, worker, index, summary, findings, linerange, titles, append, compaction
- [X] [sessions/storage.md](sessions/storage.md) — Session folder, message format, replay blocks, sanitization, resume, auto-naming, usage report.
  Keywords: session, storage, messages, replay, sanitization, resume, naming, usage, folder, persistence

## telegram

- [X] [telegram/telegram.md](telegram/telegram.md) — Telegram bridge: instance model, polling, turn control, commands, streaming handler, sudo approval.
  Keywords: telegram, bridge, polling, commands, stop, streaming, photos, instance, sudo, state

## tools

- [X] [tools/images.md](tools/images.md) — Image input through read_file with resize bound, and Telegram photo delivery.
  Keywords: images, resize, jpeg, readfile, multimodal, telegram, photos, bound, parts, lowering
- [X] [tools/tools.md](tools/tools.md) — Native tool registry, descriptions, shell and file tools, and interactive model switching.
  Keywords: tools, registry, shell, readfile, writefile, replaceblock, descriptions, sudo, timeout, model_change
- [X] [tools/web.md](tools/web.md) — Native fetch and search tools, configurable search backend, and the /search command.
  Keywords: web, fetch, search, duckduckgo, brave, serper, html, extraction, backend, keys
