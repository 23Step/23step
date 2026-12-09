# 23step Watchtower — Open-Source Security Policies & Network Configs

This directory contains the canonical, community-maintainable **Watchtower** safety presets and JSON schemas embedded in `23step` (`cli`, `daemon`, `serve --open`, and the self-hosted/cloud server).

## Safety levels

Every organization defaults to **`off`** (passive inventory only, zero blocking). Admins can select a preset from the **Watchtower** tab (`/app/watchtower`) or customize any YAML/JSON file directly:

| Preset | Policy (`policies/presets/*.yaml`) | Network Proxy (`network/presets/<level>/*.yaml`) |
| --- | --- | --- |
| **`off`** | Disabled (passive inventory only) | Disabled |
| **`relaxed`** | Blocks catastrophic `rm -rf`, disk wipes, raw PEM keys; asks on protected force-push & destructive SQL | Schema-pin alerts, built-in secret alerts, critical metadata/tunnel blocks |
| **`balanced`** | Team baseline — protects local credentials, `.env.prod`, git history/hooks, `curl \| sh`, SQL, IMDS, prompt injections, sabotage reasoning, and hook tampering | Schema pinning (`ask`), built-in secret DLP (`deny`), risky tunnel/paste domain blocks, lethal-trifecta toxic-flow taint tracking (`ask`) |
| **`strict`** | High-assurance — hard-denies credential stores, keychain dumps, API tokens, remote script pipes, force-push, `--no-verify`, hook edits; asks on `.env`, `sudo`, protected paths, package installs | Default-`ask` outbound domains, strict MCP pin/npx enforcement, response redaction + entropy checks, hard taint `deny` |

## Directory layout

```text
security/
├── README.md
├── schema/
│   ├── policy.schema.json          # Draft 2020-12 schema for policy.yaml
│   └── network.schema.json         # Draft 2020-12 schema for domains/mcp/dlp/taint configs
├── policies/
│   └── presets/
│       ├── off.yaml
│       ├── relaxed.yaml
│       ├── balanced.yaml
│       └── strict.yaml
└── network/
    └── presets/
        ├── off/{domains,mcp,dlp,taint}.yaml
        ├── relaxed/{domains,mcp,dlp,taint}.yaml
        ├── balanced/{domains,mcp,dlp,taint}.yaml
        └── strict/{domains,mcp,dlp,taint}.yaml
```

## Contributing a new security check

1. Pick the right file:
   - **Agent event regex check** (`prompts`, `thoughts`, `tool_calls`, `tool_results`, `shell_commands`, `file_reads`, `file_edits`, `mcp_calls`, `mcp_results`, `all`) → edit the appropriate preset(s) in `security/policies/presets/`.
   - **Outbound domain / path gate** → `security/network/presets/<level>/domains.yaml`.
   - **MCP server / tool RBAC or pin rule** → `security/network/presets/<level>/mcp.yaml`.
   - **DLP / secret / response scrubbing rule** → `security/network/presets/<level>/dlp.yaml`.
   - **Stateful toxic-flow ("lethal trifecta") rule** → `security/network/presets/<level>/taint.yaml`.
2. Use **RE2-compatible** regular expressions (Go `regexp` — linear time, ReDoS-safe; no backreferences or lookarounds).
3. Sync the embedded Go copies and run validation:
   ```bash
   make sync-security
   ./23step watchtower validate security/policies/presets/*.yaml
   ./23step watchtower test --preset balanced --type shell_commands --input "git push --force origin main"
   cd cli && go test ./pkg/watchtower/...
   ```
4. Open a PR with at least one positive and one benign negative test case!

## Standalone MCP / Skill / Repo Scanner

For scanning third-party MCP servers, `SKILL.md` skills, `AGENTS.md` / `CLAUDE.md` rule files, hook configs, and `tools/list` schemas before installing them, see the companion MIT-licensed repo **[`23Step/23step-scanner`](https://github.com/23Step/23step-scanner)**.
