---
name: inspect-ssh-host
description: Deterministic read-only inspection of an authorized SSH host.
---

# inspect-ssh-host

Use the managed internal `doops_ssh_inspect` route for an authorized SSH target. The route accepts host, port, username, session and managed runtime credential handle. It rejects arbitrary command arguments and performs a fixed read-only collection with per-command timeouts.

Results use `status` values `pass`, `warning`, or `critical`, with `metrics[]`, `checks[]`, and `charts[]`. Transport failures are reported as `auth_failed`, `unreachable`, `timeout`, `command_missing`, or `host_key_blocked`; unavailable metrics remain absent.
