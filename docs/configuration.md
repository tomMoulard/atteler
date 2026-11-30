# Configuration

> Layered YAML/JSON configuration, generation knobs, and the routing/agent schema.

Atteler runs without any config file. When you want to pin models, define agents,
or tune routing, drop a YAML (or JSON) file in one of the locations below.

To discover what you can set, start from a generated template and the resolved
search paths:

```sh
atteler config template          # print starter YAML (also: --print-config-template)
atteler config paths             # show search paths (also: --list-config-paths)
atteler config validate          # strict schema gate
atteler config explain default_model   # trace where a value came from
```

## Load order & precedence

Layers load lowest precedence first; later layers override earlier ones:

1. **Imported sibling-harness defaults** — best-effort imports from local coding
   harnesses (Codex, Claude Code, OpenCode, Forge). Lowest precedence; visible
   via `atteler config explain`.
2. **Global config** — `$XDG_CONFIG_HOME/atteler/config.{yaml,yml,json}` (or
   `~/.config/atteler/...`).
3. **Project config** — `./.atteler/config.{yaml,yml,json}`, then
   `./.atteler.{yaml,yml,json}`. The `.atteler/config.*` form is
   ignored/private by this repository's artifact policy; use root
   `./.atteler.yaml`, `./.atteler.yml`, or `./.atteler.json` for reviewed
   shared config.
4. **`ATTELER_CONFIG` / `--config`** — extra files (platform path-list
   separator); highest-precedence config files.
5. **Runtime choices** — persisted state, CLI flags (`--model`, generation
   overrides), and runtime agent/model selection.

Provider and agent maps **merge by name**, and fields inside the same provider or
agent override independently. Lists **replace in full** when set in a later layer
(`fallback_models`, `context.references`, hook lists, `plugins.paths`, per-agent
`tools`).

## The YAML schema

A representative file. Run `atteler config template` for the full annotated
version.

```yaml
version: 1

default_provider: openai
default_model: gpt-4.1-mini
fallback_models: ["gpt-4.1", "gpt-4.1-nano"]
autonomy: medium

# auto: true        # default interactive sessions into orchestrator mode
                    # (true => "auto"; or name a playbook such as
                    # bug-hunt or autoresearch)

model_aliases:
  fast: openai/gpt-4.1-mini

# Roles keep task intent separate from concrete models; the router scores the
# preferred model plus fallbacks against capabilities, budget, and availability.
models:
  planner:
    preferred: openai/gpt-4.1
    fallback: openai/gpt-4.1-mini
    required_capabilities: ["tools", "json_schema"]
    max_cost_usd: 0.25
    max_latency_ms: 2500

research:
  source_policy:
    trusted_domains: [go.dev, github.com, docs.github.com]
    denied_domains: [example-content-farm.com]
    prefer_source_types: [official_docs, source_code, standard_or_spec]
    allow_low_trust_sources: true
    warn_on_low_trust_sources: true
    require_evidence_for_high_impact_claims: false
```

Bare model names resolve only by exact provider-catalog claim, a `model_aliases`
entry, or a `models.<role>` entry. If two providers claim the same bare name,
Atteler reports the collision unless `default_provider`/`default_model` or a role
routing policy makes the choice deterministic.

### Research source policy

`research.source_policy` controls source-quality metadata for local-first
research runs and retrieval results. It can prefer trusted domains/source types,
exclude known-bad domains, warn when weak evidence is included, and use source
quality as a retrieval tie-breaker for equally relevant results.

- `trusted_domains` marks matching domains and subdomains as high trust.
- `denied_domains` excludes matching URL sources from research artifacts and
  retrieval results.
- `prefer_source_types` boosts source types such as `official_docs`,
  `source_code`, `standard_or_spec`, `academic`, `issue_discussion`, `forum`,
  `news`, or `unknown`.
- `allow_low_trust_sources` defaults to `true`, so brainstorming and early
  exploration remain usable.
- `warn_on_low_trust_sources` defaults to `true`, so weak evidence is visible.
- `require_evidence_for_high_impact_claims` defaults to `false`; evidence-first
  is a recommendation unless a project explicitly requires it.

Harness guidance files (`AGENTS.md`, `CLAUDE.md`, `.cursor/rules/*`, and
similar instruction files) are also scanned for simple source restrictions,
preferred source types, and citation requirements. Explicit CLI flags for a run
have the highest precedence, followed by Atteler config, harness guidance,
global config, and built-in defaults.

### Auto mode

`auto` defaults **interactive** sessions into orchestrator ("auto") mode, in
which the main model forks atteler into worker sub-agents through the bash tool.
Accepts a boolean (`auto: true` behaves exactly like passing `--auto`, selecting
the default `auto` playbook) or a mode name (`auto: bug-hunt` or
`auto: autoresearch`). It applies to the TUI only — headless one-shots stay
opt-in via `--auto`, and a `--auto`/`--auto=<mode>` flag always overrides the
config value. Because forking needs the bash tool, auto mode raises the autonomy
floor to `medium`. Autoresearch runs that create branches/commits need
`--autonomy high` or the `atteler autoresearch` helper, which sets that floor for
the isolated run. See `--auto-max-depth` for the recursion cap.

### Providers

Built-in providers (`anthropic`, `claude-code`, `codex`, `openai`, `ollama`)
need no options at all — `anthropic: {}` is valid. Every key below is an
optional override. Custom endpoints use `type: openai_compatible` (or an alias
such as `groq`, `vllm`, `azure_openai`). See [Providers](providers.md) for the
full runtime, credential, and trust-boundary details.

#### Full provider example (with defaults)

Copy-pastable, with every key set to its default value:

```yaml
providers:
  openai:                                       # any provider name
    disabled: false                             # default: false
    local: false                                # default: false
    auto_start: false                           # default: false (Ollama only)
    disable_private_adapter: false              # default: false (codex/claude-code only)
    base_url: https://api.openai.com            # default: provider-specific
    type: ""                                    # default: "" (built-ins need no type)
    api_key_env: OPENAI_API_KEY                 # default: provider-specific
    api_key_header: Authorization               # default: Authorization
    api_key_scheme: Bearer                      # default: Bearer
    chat_completions_path: /v1/chat/completions # default: /v1/chat/completions
    embeddings_path: /v1/embeddings             # default: /v1/embeddings
    models_path: /v1/models                     # default: /v1/models
    api_version: ""                             # default: "" (none)
    models: []                                  # default: [] (use built-in catalog)
    capabilities: []                            # default: [] (inferred from provider)
    timeout_seconds: 120                        # default: 120
    credential_policy:                          # default: borrow known local stores
      allowed_providers: []                     # default: [] (any provider)
      allowed_stores: [env, codex_auth_json, claude_code_keychain, claude_code_file, forge_credentials] # default: known borrowed stores
      allow_borrowed_oauth: true                # default: true
      allow_refresh: true                       # default: true
      allow_write_back: true                    # default: true
    retry:
      max_attempts: 2                           # default: 2 (0 disables)
      initial_backoff_ms: 1000                  # default: 1000
      max_backoff_ms: 10000                     # default: 10000
      max_elapsed_ms: 30000                     # default: 30000
      jitter_fraction: 0.2                      # default: 0.2
```

#### `disabled`

Turn this provider off entirely — it is neither constructed nor routed to.

- **Default:** `false`

```yaml
providers:
  ollama:
    disabled: true
```

#### `local`

Mark the endpoint as local so `prefer_local` model roles favour it. A loopback
`base_url` implies this too.

- **Default:** `false`

```yaml
providers:
  vllm:
    local: true
```

#### `auto_start`

Ollama only: let Atteler run `ollama serve` automatically for a loopback base
URL before its first request.

- **Default:** `false`

```yaml
providers:
  ollama:
    auto_start: true
```

#### `disable_private_adapter`

Disable the borrowed-credential adapter for `codex`/`claude-code` without
disabling the provider. Equivalent to the `ATTELER_DISABLE_*_ADAPTER` env vars.

- **Default:** `false`

```yaml
providers:
  codex:
    disable_private_adapter: true
```

#### `base_url`

Override the provider endpoint URL.

- **Default:** provider-specific (`openai` → `https://api.openai.com`,
  `ollama` → `http://127.0.0.1:11434`; required for custom endpoints).

```yaml
providers:
  openai:
    base_url: https://api.openai.com
```

#### `type`

Provider type for custom endpoints: `openai_compatible`, or an alias
(`groq`, `vllm`, `azure_openai`). Built-in providers need no `type`.

- **Default:** `""` (none)

```yaml
providers:
  groq:
    type: openai_compatible
    base_url: https://api.groq.com/openai/v1
    api_key_env: GROQ_API_KEY
```

#### `api_key_env`

Name of the environment variable holding the API key.

- **Default:** provider-specific (e.g. `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`).

```yaml
providers:
  groq:
    api_key_env: GROQ_API_KEY
```

#### `api_key_header`

HTTP header that carries the API key.

- **Default:** `Authorization`

```yaml
providers:
  azure:
    api_key_header: api-key
```

#### `api_key_scheme`

Auth scheme/prefix prepended to the key in the header.

- **Default:** `Bearer`

```yaml
providers:
  azure:
    api_key_scheme: ""   # send the raw key with no prefix
```

#### `credential_policy`

Controls which credential sources Atteler may use for a provider. By default
Atteler borrows the well-known local credential stores it can find — `env`,
`codex_auth_json`, `claude_code_keychain`, `claude_code_file`, and
`forge_credentials` — and may read, use, refresh, and write them back, so it
reuses your existing Codex/Claude Code/ForgeCode subscriptions out of the box.
Stores outside that list and the `*` wildcard still require an explicit opt-in.

To lock a provider down, configure an explicit `credential_policy`. A configured
policy replaces the default rather than extending it, and any field you omit
falls back to its conservative zero value (`allow_borrowed_oauth`,
`allow_refresh`, and `allow_write_back` default to `false` once you configure the
block):

```yaml
providers:
  codex:
    credential_policy:
      allowed_stores: [env]                 # do not borrow ~/.codex/auth.json
  claude-code:
    credential_policy:
      allowed_stores: [claude_code_keychain, claude_code_file]
      allow_borrowed_oauth: true
      allow_refresh: true
      allow_write_back: true
  anthropic:
    credential_policy:
      allowed_stores: [env, forge_credentials, claude_code_keychain, claude_code_file]
      allow_borrowed_oauth: true
      allow_refresh: true
      allow_write_back: true
```

Supported stores are `env`, `forge_credentials`, `claude_code_keychain`,
`claude_code_file`, and `codex_auth_json`. `allowed_providers` narrows the
resolved provider name for the policy (for example `anthropic`, `codex`, or
`openai`); external CLI ownership is gated by `allowed_stores` and
`allow_borrowed_oauth`. Borrowed OAuth values still require
`allow_borrowed_oauth: true` even when they arrive via the `env` store, such as
`CLAUDE_CODE_OAUTH_TOKEN` (it is on by default but off once you configure a
policy that omits it). Omitting `credential_policy` entirely keeps the borrow
default; setting `allowed_stores: []` on a configured policy is an explicit
deny-all. Set `ATTELER_TRUST_BORROWED_CREDENTIALS=1` to widen the default to all
stores (`*`), or `ATTELER_DISABLE_PRIVATE_ADAPTERS=1` /
`disable_private_adapter` to turn borrowing off entirely.
Refresh/write-back attempts, failures, and CAS-conflict decisions are written to
`credential_events.jsonl` under `ATTELER_COMMAND_AUDIT_DIR` (or the default
temporary audit directory) with redacted locations and hashed identifiers.

#### `chat_completions_path`

Request path for chat completions on custom endpoints.

- **Default:** `/v1/chat/completions`

```yaml
providers:
  custom:
    chat_completions_path: /openai/v1/chat/completions
```

#### `embeddings_path`

Request path for embeddings on custom endpoints.

- **Default:** `/v1/embeddings`

```yaml
providers:
  custom:
    embeddings_path: /openai/v1/embeddings
```

#### `models_path`

Request path for model listing / health checks on custom endpoints.

- **Default:** `/v1/models`

```yaml
providers:
  custom:
    models_path: /openai/v1/models
```

#### `api_version`

API version sent as a query parameter or header (e.g. Azure OpenAI).

- **Default:** `""` (none)

```yaml
providers:
  azure:
    api_version: "2024-06-01"
```

#### `models`

Explicit model IDs this provider serves. Overrides the built-in catalog.

- **Default:** `[]` (use the built-in catalog)

```yaml
providers:
  groq:
    models: ["llama-3.3-70b-versatile"]
```

#### `capabilities`

Capability tags (`chat`, `tools`, `json_schema`, `local`, …) used by routing to
match roles and reject unsupported knobs.

- **Default:** `[]` (inferred from the provider)

```yaml
providers:
  groq:
    capabilities: ["chat", "tools", "json_schema"]
```

#### `timeout_seconds`

Per-request HTTP timeout, in seconds.

- **Default:** `120`

```yaml
providers:
  ollama:
    timeout_seconds: 300
```

#### `retry`

Retry policy for transient (429/5xx) responses.

- **Defaults:** `max_attempts: 2` (extra retries after the first request; `0`
  disables), `initial_backoff_ms: 1000`, `max_backoff_ms: 10000`,
  `max_elapsed_ms: 30000`, `jitter_fraction: 0.2`.

```yaml
providers:
  openai:
    retry:
      max_attempts: 4
      initial_backoff_ms: 500
      max_backoff_ms: 20000
      max_elapsed_ms: 60000
      jitter_fraction: 0.3
```

### Agents

Agents are defined under `agents.<name>:`. Every key is optional — an agent can
be as small as a `description` and a `system_prompt`. Generation knobs
(`temperature`, `top_p`, `seed`, `model_mode`, `reasoning_level`, `max_tokens`)
set here override the global `generation:` block for this agent, and CLI flags
override both. An agent's `routing_policy` layers on top of any model-role
constraints, so per-agent provider bans and budget caps still apply.

#### Full agent example (with defaults)

Copy-pastable, with every key shown. Most keys have no built-in default; the
values below are illustrative, and a comment marks the true default where one
exists:

```yaml
agents:
  reviewer:                                  # any agent name
    description: Code review specialist      # default: "" (none)
    model: gpt-4.1-mini                       # default: "" (use default_model/routing)
    fallback_models: ["gpt-4.1-nano"]         # default: [] (use global fallback_models)
    mode: ""                                  # default: "" (none)
    model_mode: default                       # default: inherits generation (default)
    reasoning_level: high                     # default: inherits generation
    temperature: 0                            # default: inherits generation
    top_p: 1                                  # default: inherits generation
    seed: 1                                   # default: inherits generation
    max_tokens: 2048                          # default: inherits generation
    system_prompt: You are a concise code reviewer.  # default: "" (none)
    personality: ""                           # default: "" (none)
    triggers: ["review this", "code review"]  # default: [] (none)
    capabilities: ["review", "security"]      # default: [] (none)
    references: ["docs/style.md"]             # default: [] (none)
    tool_policy: deny                        # default: deny; allow-all is explicit legacy compatibility
    tools:                                    # default: omitted/{} (no tools allowed)
      read: true                             # capability grant: read, glob, grep
      search: true                           # capability grant: glob, grep
      shell.readonly: false                  # capability grant: read-only bash commands only
    hidden: false                             # default: false
    routing_policy:                           # default: none
      preferred_providers: ["openai"]         # default: [] (none)
      banned_providers: ["ollama"]            # default: [] (none)
      banned_models: []                       # default: [] (none)
      required_capabilities: ["tools"]        # default: [] (none)
      max_budget: 0.25                        # default: 0 (no cap)
      max_latency_ms: 0                       # default: 0 (no cap)
      max_ttft_ms: 0                          # default: 0 (no cap)
      require_fresh_metadata: false           # default: false
```

#### `description`

Human-readable summary shown in `atteler agents list`.

- **Default:** `""` (none)

```yaml
agents:
  reviewer:
    description: Code review specialist
```

#### `model`

Preferred model for this agent.

- **Default:** `""` (falls back to `default_model` / role routing)

```yaml
agents:
  reviewer:
    model: gpt-4.1-mini
```

#### `fallback_models`

Ordered fallbacks tried if the preferred model is unavailable.

- **Default:** `[]` (uses the global `fallback_models`)

```yaml
agents:
  reviewer:
    fallback_models: ["gpt-4.1-nano"]
```

#### `mode`

Agent execution mode.

- **Default:** `""` (none)

```yaml
agents:
  reviewer:
    mode: ""
```

#### `model_mode`

`default` or `fast` (`fast` maps to the priority service tier for the
OpenAI-family providers).

- **Default:** inherits the global `generation.model_mode` (`default`)

```yaml
agents:
  reviewer:
    model_mode: fast
```

#### `reasoning_level`

Reasoning effort: `low`, `medium`, or `high`.

- **Default:** inherits the global `generation.reasoning_level`

```yaml
agents:
  reviewer:
    reasoning_level: high
```

#### `temperature`, `top_p`, `seed`, `max_tokens`

Per-agent generation knobs. Omitted values are not sent to the provider;
`temperature: 0` and `seed: 1` are explicit deterministic choices.

- **Default:** inherits the global `generation:` block

```yaml
agents:
  reviewer:
    temperature: 0
    top_p: 1
    seed: 1
    max_tokens: 2048
```

#### `system_prompt`

The agent's system prompt. (`prompt` is a **deprecated** alias.)

- **Default:** `""` (none)

```yaml
agents:
  reviewer:
    system_prompt: >
      You are a concise code reviewer.
```

#### `personality`

Optional persona/style modifier layered onto the prompt.

- **Default:** `""` (none)

```yaml
agents:
  reviewer:
    personality: terse and direct
```

#### `triggers`

Phrases that route to this agent via `@agent` mention or auto-selection.

- **Default:** `[]` (none)

```yaml
agents:
  reviewer:
    triggers: ["review this", "code review"]
```

#### `capabilities`

Capability tags this agent requires/advertises for routing.

- **Default:** `[]` (none)

```yaml
agents:
  reviewer:
    capabilities: ["review", "security"]
```

#### `references`

Default `@path` context references automatically attached when this agent runs.

- **Default:** `[]` (none)

```yaml
agents:
  reviewer:
    references: ["docs/style.md", "CONTRIBUTING.md"]
```

#### `tools`

Capability or tool allow/deny map. Prefer capability-scoped grants (`read`,
`search`, `shell.readonly`, `shell.write`, `network`, `filesystem.write`) over
raw tool names. `shell.readonly` advertises bash but denies mutating shell commands at runtime,
and shell network commands also require `network: true`. Unlisted tools are denied unless
`tool_policy: allow-all` is set. Explicit `false` entries take precedence over
overlapping raw-tool or capability grants, so a broad deny such as
`filesystem.write: false` blocks `write: true` and `edit: true`.

- **Default:** omitted or `{}` denies every tool. Use explicit capability grants.
- **Compatibility:** set `tool_policy: allow-all` only when a legacy agent should receive every advertised tool, including future tools.

```yaml
agents:
  reviewer:
    tools:
      read: true             # read, glob, grep
      search: true           # glob, grep
      network: false         # network-capable shell commands
      filesystem.write: false
      shell.readonly: false
```

#### `hidden`

Hide the agent from listings and selection UIs.

- **Default:** `false`

```yaml
agents:
  internal-helper:
    hidden: true
```

#### `routing_policy`

Per-agent routing constraints, layered on top of model-role constraints. Sub-keys:

- `preferred_providers` (`[]`) — providers to try first.
- `banned_providers` (`[]`) — providers this agent must never use.
- `banned_models` (`[]`) — models this agent must never use.
- `required_capabilities` (`[]`) — capabilities a candidate model must advertise.
- `max_budget` (`0` = no cap) — max estimated cost (USD) per request.
- `max_latency_ms` (`0` = no cap) — reject candidates slower than this.
- `max_ttft_ms` (`0` = no cap) — reject on time-to-first-token over this.
- `require_fresh_metadata` (`false`) — require live (not static-fallback) catalog metadata.

```yaml
agents:
  reviewer:
    routing_policy:
      preferred_providers: ["openai"]
      banned_providers: ["ollama"]
      required_capabilities: ["tools"]
      max_budget: 0.25
```

#### `feedback_guidance`

Auditable, feedback-derived prompt instructions. Normally written and managed by
the feedback system rather than by hand.

- **Default:** `[]` (none)

## MCP servers

Configure a stdio MCP (Model Context Protocol) server under `mcp.servers`, and
the model can call its tools during chat and `--once` runs. Subagents run
through `--once`, so they get the same tools.

```yaml
mcp:
  servers:
    github:
      command: github-mcp-server
      args: ["stdio"]
      env:
        GITHUB_PERSONAL_ACCESS_TOKEN: ghp_example
      cwd: /path/to/repo      # optional
    linear:
      disabled: true          # turn off a server that another layer defines
```

Each server entry is replaced as a whole by a higher-precedence layer. Atteler
also imports stdio servers from `mcpServers` in `~/.claude.json` (user scope
and the project entry nearest to the working directory), from
`[mcp_servers.<name>]` in `~/.codex/config.toml`, and from `mcp.<name>` with
`type: local` in OpenCode config. Remote HTTP and SSE servers are reported as
ignored by `atteler config explain`.

Atteler starts the servers on the first request that uses tools, and stops
them when the session ends. If a server fails to start, Atteler shows a
warning and continues with the other servers.

The model sees each tool as `mcp__<server>__<tool>`. The tool keeps the input
schema of its server, and its description names the server. These rules apply
to each call:

| Autonomy | MCP tool call |
| --- | --- |
| `low` | Not advertised, and no server starts. |
| `medium` | Allowed when the server marks the tool `readOnlyHint`. Other tools ask for confirmation. |
| `high`, `full` | Allowed. |

The permission policy also applies to each call as the action
`mcp tool <server>/<tool>`, and to each server start as `mcp server <server>`.
An agent with a restricted tool policy gets an MCP tool only through a grant
in its `tools:` map. A grant can be an exact name or a glob, for example
`mcp__github__*: true` or `mcp__github__delete_*: false`.

Each call emits a `tool_execute` event. The event metadata holds `mcp_server`,
`mcp_tool`, `status`, `duration_ms`, and `argument_keys`, but never the
argument values.

## Generation knobs

Generation settings layer: global `generation:` → per-agent → CLI overrides
(`--temperature`, `--top-p`, `--seed`, `--reasoning-level`, `--max-tokens`).
Omitted values are **not** sent to providers — `temperature: 0` and `seed: 1` are
explicit deterministic choices, not "unset".

```yaml
generation:
  temperature: 0
  top_p: 1
  seed: 1
  model_mode: default       # "fast" maps to service_tier=priority for OpenAI-family
  reasoning_level: medium
  max_tokens: 2048
```

### Agent-loop budgets

`agent_loop:` caps a single agent loop. `0` (or omitted) means no ceiling.
Ceilings are cumulative across the loop and **fail closed** for unpriced or
unmetered models when set.

```yaml
agent_loop:
  max_iterations: 0       # tool-use turns
  max_model_calls: 0
  max_tool_calls: 0
  max_cost_micros: 0      # 1000000 = 1.0 currency unit
  max_input_tokens: 0
  max_output_tokens: 0
  max_wall_time: "0"      # Go duration, e.g. "30m"
  checkpoint_interval: 0  # prompt to continue every N iterations
```

## Context and project instructions

Atteler automatically loads project instruction files into a pinned system
context block. For each directory from the Git repository root down to the
working directory, it selects `AGENTS.md` when present, otherwise `CLAUDE.md`.
The block is compressed with contextpack before each request and appears in
`atteler config explain` under `runtime.project_instructions.*`.
Discovery is separate from `context.reference_policy` glob allow/deny rules so
repository memory is not accidentally suppressed; set `enabled: false` to opt
out.

```yaml
context:
  project_instructions:
    enabled: true      # set false to opt out
    max_tokens: 8192   # token budget before the block is pinned into requests
  references:
    - docs/architecture.md
```

## Imported sibling-harness defaults

When present, Atteler imports defaults from `~/.codex/config.toml`,
`~/.claude/settings.json` / `~/.claude.json`, OpenCode config + agent markdown,
and Forge `.forge.toml`. OpenCode agents merge into the normal agent registry.
Stdio MCP servers from Claude Code, Codex, and OpenCode merge into
`mcp.servers` (see [MCP servers](#mcp-servers)).
These are lowest precedence; `atteler config explain` shows each imported value's
source path and `harness-import` precedence, and surfaces importer warnings.

## Diagnostics

| Command | Use |
| --- | --- |
| `atteler config validate` | Strict schema gate; non-zero on parse/unknown-field/migration errors. |
| `atteler config doctor-offline` | Provider-independent readiness for CI; no network/credentials. JSON output supported. |
| `atteler config doctor` | Adds provider-aware credential and health checks. |
| `atteler config explain [prefix]` | Trace a field (e.g. `providers.openai`, `runtime.selected_model`). |
| `atteler config report` | Redacted YAML diagnostics bundle for issue reports. |
| `atteler config migrate` | Rewrite config + state files to the current schema. |

Read-only aliases such as `DEBUG_ATTELER_CONFIG_REPORT=1` and
`DEBUG_ATTELER_EXPLAIN_CONFIG_FIELD=providers.openai` trigger the same
inspection.

## Hooks

Lifecycle hooks are configured under top-level `hooks:` and run as local
subprocesses with least-privilege, schema-filtered payloads (`metadata` default,
`summary`, or `full`). See [Hooks](hooks.md) for event types, payload modes, and
privacy rules.

## Environment variables

- `ATTELER_CONFIG` — extra config paths.
- `ATTELER_SESSION_DIR` / `--session-dir` — session store location.
- `ATTELER_OLLAMA_AUTO_START=false` — disable Ollama auto-spawn.
- `OPENAI_BASE_URL` / `ANTHROPIC_BASE_URL` / `OLLAMA_BASE_URL` — per-provider URL overrides.
- `ATTELER_DISABLE_PRIVATE_ADAPTERS=1` — disable the `codex`/`claude-code` borrowed-credential adapters.

See the [CLI reference](cli-reference.md) for the full flag catalog.
