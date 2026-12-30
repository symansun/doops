# doops Model & Deployment Standards

This document defines the model configuration used by `doops ask` through the
embedded doagent runtime.

## Runtime Configuration

`doops-agent` starts doagent as an ACP HTTP service on `127.0.0.1:$DO_AGENT_PORT`
(default `9000`). When `DO_AGENT_URL` is omitted, it is derived from that same
port so the Agent never starts a second ACP HTTP process on a different port. The
only settings file doagent reads is:

```text
/root/.agent/settings.json
```

No environment variable or command-line flag selects another file.

## Model Provider Delivery

An Agent deploys without any model configuration. At start the entrypoint runs
`doops-agent doagent-settings`, which writes the fixed settings file with the
runtime MCP servers and permissions only; doagent starts and reports
"no model configured" until a model arrives.

The model comes from the Gateway as a `modelProvider` credential. Gateway
resolves the effective model for `(user, cluster, instance)` in a single
precedence order shared across AI Assistant (`doops_agent_prompt`) and Terminal AI:

1. **User-provided personal model (BYOK)**: an active promoted `personal`
   `modelProvider` credential owned by the caller and bound to `(cluster, instance)`.
   On the Agent, personal models are isolated under per-user namespaced provider
   keys (`u_<ownerHash>_<provider>`) inside `/root/.agent/settings.json` so a
   user's own key never overwrites the target default or another user's personal
   model, and other users cannot select or inherit it.
2. **Target-dedicated platform model**: an active promoted `platform`
   `modelProvider` credential explicitly bound to `(cluster, instance)`.
3. **Platform shared model**: one active promoted `platform` `modelProvider`
   designated by a platform admin (`PUT /v1/admin/model-policy`), inherited
   automatically by any Agent whose per-target `use_platform_model` switch is
   enabled (default `true`; toggleable per Agent via
   `PUT /v1/admin/targets/model-policy`). Turning `use_platform_model` off on an
   Agent stops shared-token delivery and cleans up the shared model slot on that
   Agent so it only runs with a target-dedicated or user-provided model.

Delivery timing, the no-reprobe rule, zero-on-disk loopback credential vault proxying,
and payload/verification/revocation rules are defined in
[CREDENTIAL_RESOURCES.md](CREDENTIAL_RESOURCES.md#model-provider).
Real upstream model API keys remain strictly inside `doops-agent` process memory;
`/root/.agent/settings.json` stores only an ephemeral loopback vault URL and a
per-slot opaque proxy token (`dvp_*`). doagent reads `/root/.agent/settings.json`
for every new session, so delivery, rotation, and policy toggles take effect without
restarting it. No Kubernetes Secret, ConfigMap or host file holds raw model keys,
and the Chart has no model settings values.

Model metadata reports the model selected in the current target settings. ACP initialization confirms the connection, while each new session loads the current binding, including a model delivered or rotated after startup.

The image must not supply a provider, infer a credential, or reset the
delivered model during an upgrade. Installation and upgrade procedures belong
to [CLUSTER_INSTALL_GUIDE.md](CLUSTER_INSTALL_GUIDE.md) and
[BUILD_DEPLOY_SOP.md](BUILD_DEPLOY_SOP.md); their values contain no model settings.
Business Helm delivery is defined in
[NATURAL_LANGUAGE_DEPLOYMENT.md](NATURAL_LANGUAGE_DEPLOYMENT.md).

## Model Selection

This repository ships **no default provider, endpoint or model**. The model is
chosen per target in the Gateway and delivered as a `modelProvider` credential
(see [CREDENTIAL_RESOURCES.md](CREDENTIAL_RESOURCES.md#model-provider)); `doops ask`
runs with whatever that binding delivers.

Skills, images and Chart values stay model-agnostic: never hard-code a vendor,
endpoint, model ID, API-key shape or "use model X" instruction in a skill, a
document or a deployment value. Configure or rotate the model through the
`modelProvider` lifecycle; inspect what a target currently has:

```bash
doops -session <session> credential list --target <target>
```

### Optional Role-Level Subagent Overrides

When the interactive `Agent` tool spawns built-in read-only ops subagents
(`ops-explorer` for multi-host/log evidence gathering, `ops-verifier` for
zero-context RCA and post-change verification), each subagent inherits the
active target session model by default.

Operators who configure multiple model slots or tiers on an external model
gateway may optionally override a specific subagent role via
`DO_AGENT_ROLE_MODEL_<ROLE_UPPER>` (for example
`DO_AGENT_ROLE_MODEL_OPS_EXPLORER` or `DO_AGENT_ROLE_MODEL_OPS_VERIFIER`;
see [CONFIGURATION.md](CONFIGURATION.md)). This mechanism remains strictly
model-agnostic: DoOps ships no default role-to-model mapping, and if an
overridden model is absent or unavailable, `doagent` logs a warning and falls
back to the parent session's active model.

## Token Metering & Quota Governance (External Model Gateways)

DoOps Gateway records per-call model identifiers and token counts (`input_tokens`,
`output_tokens`, `total_tokens`) in audit and platform monitoring views for
observability, while intentionally staying **gateway-open and quota-agnostic**
(DoOps does not impose per-action quotas or embed a billing ledger).

When an organization requires unified token budgets, team or application quotas,
cost attribution, rate limiting, or real-time budget circuit breaking (HTTP `429`),
connect DoOps to any external OpenAI-compatible or Anthropic-compatible model
gateway (such as LiteLLM, OneAPI/NewAPI, Portkey, or AgentCloud ModelGateway)
through the standard `modelProvider` credential lifecycle:

1. Issue a scoped gateway API key on your external model gateway with the desired
   model allowlist and token/spend budget.
2. Register or rotate a `platform` (shared or target-dedicated) or `personal`
   `modelProvider` credential in DoOps whose `baseURL` points to the external
   model gateway endpoint and whose `apiKey` is that scoped key.
3. Verify and promote the credential; because `doagent` reads
   `/root/.agent/settings.json` on each new session, the cutover takes effect
   immediately with no Agent restart and zero DoOps code changes.

## Troubleshooting

If `doops ask` fails:

1. Check `DO_AGENT_URL`, default `http://127.0.0.1:9000`.
2. Verify `/usr/local/bin/do-agent --help` works inside the final image.
3. Run `doops credential list --target <target>` and confirm one active
   `modelProvider` credential is bound and promoted for this target. The Agent
   metadata reports whether a model was delivered; it never shows the key.
4. Run `doops exec` against the same target to confirm the gateway fast path is
   healthy.
