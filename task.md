# Session model switching

## Request
Let the main agent switch model and reasoning effort for skill stages. Keep worker selections independent. Save manual selections and favorite efforts separately. Keep prompts and tool schemas compact. Pilot in the coding skill.

## Decisions
- Track the manual pair, each favorite pair, and the active pair separately. Manual changes persist, including an effort change on a temporarily active model; automated changes never persist the selection.
- Keep the existing ordered favorite IDs and store optional efforts separately. An absent effort means the adapter default, not a substitution for an invalid explicit effort.
- Restrict tool selections to favorites, except the reserved `user` value, which restores the manual pair. Never substitute automatically.
- Keep the user-selected model for architecture, `task.md`, and the approval wait; do not force Sol for planning. After approval, use Ember for implementation, fixes and commits, and Sol for review. Restore `user` after the final commit across all tasks. Do not change the coding worker or its configured model.

## Tasks
### [X] 1. Persist manual and favorite pairs
- Acceptance: Restart restores the console manual model and effort. Favorite cycling applies the saved pair, `Ctrl+F` updates it without reordering, and effort cycling never rewrites the favorite. Invalid pairs do not change the active or saved selection.
- Specs: `specs/providers/reasoning-levels.md`, `specs/console/console.md`.

#### [X] 1.1 Store and apply pairs
- Area: `internal/config/config.go`, `internal/runtime/runtime.go`, `internal/console/console.go`; existing selection tests.
- Change: Add optional persisted default effort and favorite efforts keyed by ID. Load the console startup pair and preserve the current default behavior for entries with no explicit effort. Validate explicit effort before activating a pair. Persist manual console model and effort together. Apply saved effort when selecting a favorite, including through `/model`; non-favorites use the adapter default. Keep Telegram manual selection instance-scoped as it is today.
- Cases: Existing config loads unchanged; explicit unsupported effort is rejected; restart restores the pair; `Ctrl+F` overwrites an existing effort without duplicating or moving the ID; `Ctrl+R` also removes the associated effort.

### [X] 2. Add volatile main-session switching
- Acceptance: The tool lists eligible favorites, applies an eligible pair for the next LLM call without persistence, or restores the manual pair with `user`. Failed switches preserve the active pair. Workers have no tool and never inherit the temporary pair. The console bar shows the effective pair.
- Specs: `specs/runtime/core.md`, `specs/runtime/worker.md`, `specs/tools/tools.md`, `specs/console/console.md`, `specs/providers/model-roles.md`.

#### [X] 2.1 Switch and display the active pair
- Area: `internal/runtime/runtime.go`, `internal/runtime/agent_orchestration.go`, `internal/tools/`, `prompts/tools/`, console status bar and transport model selection integration.
- Change: Add `model_change` with one optional string, `model`. Omitted lists resolvable favorites with valid saved efforts; no network health probes. An exact favorite ID switches the active pair; `user` restores the latest manual pair even if it is not a favorite. Apply switches at the tool batch boundary, before the next LLM request; preserve paired tool history and existing portable replay. Retain the manual pair for worker inheritance, with all configured and named worker overrides unchanged. Register only for interactive main sessions. Refresh the console bar on a successful switch; show `default` when the model declares selectable effort but none is set.
- Cases: List is read-only; retired and invalid targets cannot be selected; successful switches update both fields without a config write; errors leave both unchanged; subsequent streaming uses the selected provider; background and foreground workers cannot invoke the tool and inherit manual values where applicable.
- Fixed: No new global prompt instructions. Keep tool description, schema, and replies compact.

### [X] 3. Encode the coding pilot and verify the feature
- Acceptance: The user-selected model handles architecture, `task.md`, and the approval wait. After approval Ember implements, fixes, and makes all commits, including the initial plan commit; Sol reviews. Repeat as needed. Switch back to Ember before committing after review, even without fixes. Restore `user` after the final commit. A failed switch blocks the stage until the user chooses a replacement.
- Specs: `specs/tools/tools.md` and affected runtime and console sections above.

#### [X] 3.1 Update skill instructions and verify end to end
- Area: `skills/skill-crud.md`, `/home/marius/blazeai/skills/coding-refactor-fix-implement-software/skill.md`, relevant runtime, config, console, and tool tests.
- Change: Add concise skill-authoring rules for model stages and resumption. Pilot with favorite IDs `openai-gpt/gpt-6.2-sol` and `commandcode/meta/muse-ember-1.1`; leave worker settings untouched. Use existing skill loading; the latest loaded version governs after an authorized edit. Do not publish or deploy.
- Cases: Planning never switches the model; approval switches to Ember before the plan commit; a failed switch to Sol blocks review on Ember; replacement resumes review without repeating implementation; successful review without fixes still switches to Ember for commit; only the final commit restores `user`. Keep tools and prompts concise. Run repository build, formatter check, vet, race tests, and pinned staticcheck.
