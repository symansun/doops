# DoOps Skill Assets (`skill/`)

This directory holds versioned Skill source assets distributed outside the Gateway database.
DoOps enforces a strict three-tier boundary across all Skill assets:

| Tier | Source location | Consumer / Runtime | Packaging |
|---|---|---|---|
| **Operator Skill** | `skill/doops/` (`SKILL.md`) | External AI coding/ops assistants (Claude Code, Codex, Antigravity) invoking `~/.local/bin/doops` | Packaged into `doops-skill.tar.gz` and installed via `backend/scripts/install.sh` into `.agent/skills/doops/` |
| **Agent Runtime Skills** | `skill/agent/` (`system_prompt.md`, `k8s/`, `doweb/`, `image-build/`, `shell/`, `dosecurity/`, etc.) | In-cluster / host `do-agent` inside the Agent container | Copied into `/app/skills` by the Agent Dockerfile |
| **Gateway Builtin Inspection Skills** | Gateway-only `builtinskills/skills_builtin/` | Control-plane Gateway (`doops-gateway`) only — **never** compiled into `doops-agent` | Embedded exclusively in the Gateway binary and dispatched over SFTP / stdin transport |

External installable ecosystem plugins (`dodns`, `doemail`, `dosql`, `cnb`, `harbor`, `docodesec`, etc.) live in top-level [`plugins/`](../plugins/README.md).
