# Contract: Playbooks (Server Skills)

**Feature**: [043](../spec.md) | **Decision**: [research.md](../research.md) R16 | **Requirements**: FR-049 to FR-053

## Layout

```text
internal/agent/playbooks/
├── playbooks.go                 # embed.FS, manifest (sha256, size), Lookup
└── skills/
    ├── build-terminal-pack/
    │   ├── SKILL.md
    │   └── references/
    │       ├── content-model.md     # node types, command modes, limits
    │       ├── run-card.md          # what the generated card covers; notes to add
    │       └── examples.md          # validated tool-call examples
    ├── run-live-game/
    │   ├── SKILL.md
    │   └── references/decisions.md  # reading the situation, proposing outcomes
    ├── design-facility-scenario/
    │   ├── SKILL.md
    │   └── references/
    │       ├── facility-model.md    # devices, transitions, bindings, faults, recovery
    │       └── examples.md
    └── rehearse-session/
        ├── SKILL.md
        └── references/checklist.md  # check kinds + narrative and secrecy review
```

- **URIs**: `skill://<name>/SKILL.md` and `skill://<name>/references/<file>.md`. The directory name equals the frontmatter `name`.
- **Frontmatter**: `name`, a Russian `description` that says when to use the playbook, and `metadata: {application-version: <x.y.z>}`. All fields are preserved verbatim.
- **Language and style**: All content is Russian. Tool names, field names, and identifiers stay in their ASCII form.

## Required content

| Playbook | Must cover | Must not |
|---|---|---|
| `build-terminal-pack` | Steps: `get_status`, then open or create the session at the pack's target path (the pack covers only the open session at its own path) and link the player configuration, `apply_authoring_changes` in steps of up to 500 changes, `preview_terminal`, `check_session`, and `write_handout_pack` with the header and notes. Also: the three command modes and their fields, IDs in `snake_case`, a new terminal forms its own group (`replace_terminal_groups` to add it to an existing one), and session content is visible to the players' browsers, so GM secrets go into the run card notes. | Invent fields, use paths inside the application bundle or its data folder, or put secrets in player-visible text. |
| `run-live-game` | Read `get_situation`, then loop `wait_for_game_event` with `after_sequence` and `broadcast_id`, taken from the previous result's `next_after_sequence` and `broadcast_id`, also after `BROADCAST_ENDED`. For each waiting decision, explain `effects.on_approve` and `effects.on_reject` and offer consequences in the world. Every player-visible change goes through `perform_live_action` and waits for the GM's confirmation. A declined or stale outcome is reported, not retried silently. | Write lines, thoughts, feelings, decisions, or actions for player characters (FR-051), reveal hacking answers, or retry a declined action. |
| `design-facility-scenario` | Devices, states, transitions with preconditions and fault effects, bindings (name, text, visibility, availability), diagnostic conditions with an explicit recovery path for each blocking effect, and recovery programs. Use `inspect_dependencies` before a delete and `preview_terminal` for each state. | Leave a blocking condition without recovery (a dead end). |
| `rehearse-session` | Run `check_session`, then group problems and notes. Add Claude's own review: narrative continuity, terminal-group meaning (each group is one in-world terminal), GM secrets in player-visible text, and the critical clue reachable without hacking. End with a short fix plan. | Edit content without the GM's request. |

## Validation (tests in `internal/agent/playbooks`)

1. The manifest is deterministic, and the digests and sizes match the embedded bytes.
2. File sizes stay within limits: each file is at most 100 KB and each skill at most 400 KB, the Claude Code limits.
3. Frontmatter parses. `name` equals the directory, and the description is non-empty and Cyrillic.
4. Every tool name in backticks in any playbook appears in the catalogue ([agent-tools.md](agent-tools.md)).
5. Every fenced block `` ```json tool=<name> `` is a valid argument for that tool's request message under `protojson`. Each runs against the demo sessions through `agent.Service` with fake ports. An example marked `expect=ok` must apply without validation issues, and one marked `expect=<code>` must fail with that code.
6. The `run-live-game` text contains the FR-051 rule sentence verbatim: «Никогда не пиши реплики, мысли, чувства, решения или действия персонажей игроков».
