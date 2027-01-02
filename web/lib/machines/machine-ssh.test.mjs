import assert from "node:assert/strict"
import test from "node:test"
import {
  buildMachineSSHTerminalOpenArgs,
  canOpenMachineSSH,
  canShowMachineSSHActions,
  decodeBase64ToUint8Array,
  DEFAULT_SFTP_MAX_BYTES,
  encodeTerminalBytesBase64,
  formatFileSize,
  joinSFTPPath,
  listJumpHostCandidates,
  listMachineSFTP,
  MachineSSHError,
  mapMachineSSHError,
  normalizeSFTPPath,
  openMachineSSHTerminal,
  parentSFTPPath,
  readMachineSFTPFile,
  splitSFTPBreadcrumbs,
} from "./machine-ssh.ts"

function ndjsonResponse(events, status = 200) {
  const body = events.map((ev) => JSON.stringify(ev)).join("\n") + "\n"
  return new Response(body, {
    status,
    headers: { "Content-Type": "application/x-ndjson; charset=utf-8" },
  })
}

test("canOpenMachineSSH validates relay target, managed credential state, and SSH address", () => {
  assert.equal(canOpenMachineSSH(null).ok, false)

  const noRelay = canOpenMachineSSH({
    asset_id: "m-1",
    name: "web-01",
    address: "10.0.0.10",
  })
  assert.equal(noRelay.ok, false)
  assert.match(noRelay.reason, /中转 Agent/)

  const withManagedCred = canOpenMachineSSH({
    asset_id: "m-2",
    name: "db-01",
    cluster: "prod",
    instance: "relay-a",
    ssh_credential: {
      credential_id: "cred_0123456789abcdef01234567",
      credential_name: "prod-ssh-key",
      credential_state: "active",
      ssh_port: 2222,
      username: "ops",
      grant_ready: true,
    },
  })
  assert.equal(withManagedCred.ok, true)

  const badCredState = canOpenMachineSSH({
    asset_id: "m-3",
    cluster: "prod",
    instance: "relay-a",
    address: "10.0.0.11",
    ssh_credential: {
      credential_id: "cred_0123456789abcdef01234567",
      credential_state: "revoked",
      ssh_port: 22,
    },
  })
  assert.equal(badCredState.ok, false)
  assert.match(badCredState.reason, /状态异常/)

  const grantNotReady = canOpenMachineSSH({
    asset_id: "m-4",
    relay_target: { cluster: "prod", instance: "relay-a" },
    ssh_credential: {
      credential_id: "cred_0123456789abcdef01234567",
      credential_state: "active",
      grant_ready: false,
    },
  })
  assert.equal(grantNotReady.ok, false)
  assert.match(grantNotReady.reason, /未对当前中转 Agent 完成授权/)

  const withAddressOnly = canOpenMachineSSH({
    id: "m-5",
    ip: "192.168.10.20",
    relay_target: { cluster: "dev", instance: "edge-1" },
  })
  assert.equal(withAddressOnly.ok, true)

  const missingCredAndAddress = canOpenMachineSSH({
    asset_id: "m-6",
    cluster: "dev",
    instance: "edge-1",
  })
  assert.equal(missingCredAndAddress.ok, false)
  assert.match(missingCredAndAddress.reason, /未绑定受管 SSH 凭据/)

  // List-row SSH/SFTP actions require an explicit SSH credential and must exclude Windows/network-device/inactive hosts.
  const managedCredMachine = {
    asset_id: "m-2",
    name: "db-01",
    cluster: "prod",
    instance: "relay-a",
    ssh_credential: {
      credential_id: "cred_0123456789abcdef01234567",
      credential_name: "prod-ssh-key",
      credential_state: "active",
      ssh_port: 2222,
      username: "ops",
      grant_ready: true,
    },
  }
  const addressOnlyMachine = {
    id: "m-5",
    ip: "192.168.10.20",
    relay_target: { cluster: "dev", instance: "edge-1" },
  }
  assert.equal(canShowMachineSSHActions(addressOnlyMachine).ok, false)
  assert.equal(canShowMachineSSHActions({ ...managedCredMachine, tags: ["os=windows"] }).ok, false)
  assert.equal(canShowMachineSSHActions({ ...managedCredMachine, tags: ["os=network-device"] }).ok, false)
  assert.equal(canShowMachineSSHActions({ ...managedCredMachine, tags: ["inactive"] }).ok, false)
  assert.equal(canShowMachineSSHActions({ ...managedCredMachine, tags: ["active", "os=linux"] }).ok, true)
})

test("buildMachineSSHTerminalOpenArgs builds direct, JumpHost, and warn/strict open payloads without secrets", () => {
  const targetMachine = {
    asset_id: "srv-app-01",
    name: "app-01",
    address: "10.20.1.15",
    cluster: "prod",
    instance: "bastion-agent",
    ssh_credential: {
      credential_id: "cred_aaaaaaaaaaaaaaaaaaaaaaaa",
      credential_name: "ops-key",
      credential_state: "active",
      ssh_port: 22022,
      username: "deploy",
    },
  }

  const direct = buildMachineSSHTerminalOpenArgs({
    sessionId: "ssh-session-1",
    machine: targetMachine,
    cols: 120,
    rows: 36,
  })
  assert.deepEqual(direct, {
    session_id: "ssh-session-1",
    op: "open",
    cols: 120,
    rows: 36,
    machine_id: "srv-app-01",
    ssh_host: "10.20.1.15",
    ssh_port: 22022,
    ssh_username: "deploy",
    ssh_strict_host_key: "accept-new",
    ssh_host_key_mode: "warn",
  })
  assert.equal("credential_ref" in direct, false)

  const jumpMachine = {
    asset_id: "srv-jump-01",
    name: "jump-01",
    address: "10.20.0.1",
    cluster: "prod",
    instance: "bastion-agent",
    ssh_credential: {
      credential_id: "cred_bbbbbbbbbbbbbbbbbbbbbbbb",
      credential_name: "jump-key",
      credential_state: "active",
      ssh_port: 22,
      username: "jumpuser",
    },
  }

  const viaJumpStrict = buildMachineSSHTerminalOpenArgs({
    sessionId: "ssh-session-2",
    machine: targetMachine,
    cols: 100,
    rows: 30,
    jumpMachine,
    hostKeyMode: "strict",
  })
  assert.equal(viaJumpStrict.ssh_host_key_mode, "strict")
  assert.equal(viaJumpStrict.ssh_strict_host_key, "accept-new")
  assert.deepEqual(viaJumpStrict.ssh_jump_hops, [
    {
      host: "10.20.0.1",
      port: 22,
      username: "jumpuser",
      credential_ref: "jump-key",
      strict_host_key: "accept-new",
      host_key_mode: "strict",
    },
  ])
  // Ensure no secret payload fields are ever emitted
  const serialized = JSON.stringify(viaJumpStrict)
  assert.doesNotMatch(serialized, /password|private_key_pem|passphrase/i)

  // Selecting the same machine as jumpMachine is ignored safely
  const selfJump = buildMachineSSHTerminalOpenArgs({
    sessionId: "ssh-session-3",
    machine: targetMachine,
    jumpMachine: targetMachine,
  })
  assert.equal(selfJump.ssh_jump_hops, undefined)

  assert.throws(() => buildMachineSSHTerminalOpenArgs({ sessionId: "  ", machine: targetMachine }), /sessionId/)
})

test("listJumpHostCandidates only returns other SSH-capable machines on the same relay target", () => {
  const self = { asset_id: "m1", address: "10.0.0.1", cluster: "c1", instance: "i1" }
  const sameRelay = { asset_id: "m2", address: "10.0.0.2", cluster: "c1", instance: "i1" }
  const otherRelay = { asset_id: "m3", address: "10.0.0.3", cluster: "c2", instance: "i1" }
  const noAddr = { asset_id: "m4", cluster: "c1", instance: "i1" }

  const candidates = listJumpHostCandidates(self, [self, sameRelay, otherRelay, noAddr])
  assert.deepEqual(
    candidates.map((m) => m.asset_id),
    ["m2"],
  )
})

test("POSIX SFTP path helpers normalize slashes, handle parent traversal, and reject NUL bytes", () => {
  assert.equal(normalizeSFTPPath(""), "/")
  assert.equal(normalizeSFTPPath("///etc//nginx/./conf.d/"), "/etc/nginx/conf.d")
  assert.equal(normalizeSFTPPath("/etc/nginx/../hosts"), "/etc/hosts")
  assert.equal(normalizeSFTPPath("/../../var/log"), "/var/log")

  assert.equal(joinSFTPPath("/", "etc"), "/etc")
  assert.equal(joinSFTPPath("/etc/nginx/", "nginx.conf"), "/etc/nginx/nginx.conf")
  assert.equal(joinSFTPPath("/etc/nginx", "../hosts"), "/etc/hosts")
  assert.equal(joinSFTPPath("/etc", "/var/log"), "/var/log")

  assert.equal(parentSFTPPath("/"), "/")
  assert.equal(parentSFTPPath("/etc"), "/")
  assert.equal(parentSFTPPath("/etc/nginx/nginx.conf"), "/etc/nginx")

  assert.deepEqual(splitSFTPBreadcrumbs("/etc/nginx"), [
    { label: "/", path: "/" },
    { label: "etc", path: "/etc" },
    { label: "nginx", path: "/etc/nginx" },
  ])

  assert.throws(() => normalizeSFTPPath("/etc/\0passwd"), /NUL/)
  assert.throws(() => joinSFTPPath("/etc", "bad\0name"), /NUL/)
  assert.throws(() => parentSFTPPath("/var/\0log"), /NUL/)
})

test("formatFileSize formats bytes cleanly across scales", () => {
  assert.equal(formatFileSize(0), "0 B")
  assert.equal(formatFileSize(-12), "0 B")
  assert.equal(formatFileSize(512), "512 B")
  assert.equal(formatFileSize(1536), "1.5 KiB")
  assert.equal(formatFileSize(12 * 1024), "12 KiB")
  assert.equal(formatFileSize(5 * 1024 * 1024), "5 MiB")
  assert.equal(formatFileSize(2.5 * 1024 * 1024 * 1024), "2.5 GiB")
})

test("listMachineSFTP calls /api/rpc doops_ssh_sftp op=list and sorts directories before files", async () => {
  let capturedBody = null
  const mockFetch = async (_url, init) => {
    capturedBody = JSON.parse(String(init.body))
    return ndjsonResponse([
      { type: "open" },
      {
        type: "result",
        result: {
          content: [
            {
              type: "text",
              text: JSON.stringify({
                path: "/etc",
                truncated: false,
                entries: [
                  { name: "hosts", path: "/etc/hosts", size: 220, mode: "-rw-r--r--", mod_time: "2026-12-01T10:00:00Z", is_dir: false, is_symlink: false },
                  { name: "nginx", path: "/etc/nginx", size: 4096, mode: "drwxr-xr-x", mod_time: "2026-12-02T10:00:00Z", is_dir: true, is_symlink: false },
                  { name: "mtab", path: "/etc/mtab", size: 12, mode: "lrwxrwxrwx", mod_time: "2026-12-01T08:00:00Z", is_dir: false, is_symlink: true },
                ],
              }),
            },
          ],
        },
      },
      { type: "done" },
    ])
  }

  const res = await listMachineSFTP({
    cluster: "prod",
    instance: "relay-1",
    sessionId: "sftp-sess-1",
    machine: {
      asset_id: "srv-1",
      address: "10.1.2.3",
      ssh_credential: { credential_id: "cred_1", ssh_port: 2222, username: "ops" },
    },
    path: "/etc/",
    fetchImpl: mockFetch,
  })

  assert.equal(capturedBody.tool, "doops_ssh_sftp")
  assert.equal(capturedBody.cluster, "prod")
  assert.equal(capturedBody.instance, "relay-1")
  assert.deepEqual(capturedBody.arguments, {
    session_id: "sftp-sess-1",
    machine_id: "srv-1",
    host: "10.1.2.3",
    port: 2222,
    username: "ops",
    op: "list",
    path: "/etc",
    strict_host_key: "accept-new",
    host_key_mode: "warn",
  })
  assert.equal(res.path, "/etc")
  assert.equal(res.truncated, false)
  assert.deepEqual(
    res.entries.map((e) => `${e.is_dir ? "d" : e.is_symlink ? "l" : "f"}:${e.name}`),
    ["d:nginx", "f:hosts", "l:mtab"],
  )
})

test("readMachineSFTPFile calls /api/rpc doops_ssh_sftp op=read and parses text/binary payloads", async () => {
  let capturedArgs = null
  const mockFetch = async (_url, init) => {
    capturedArgs = JSON.parse(String(init.body)).arguments
    return ndjsonResponse([
      {
        type: "result",
        result: {
          structuredContent: {
            path: "/etc/hosts",
            size: 27,
            truncated: false,
            is_binary: false,
            text: "127.0.0.1 localhost\n",
            content_base64: btoa("127.0.0.1 localhost\n"),
          },
        },
      },
      { type: "done" },
    ])
  }

  const file = await readMachineSFTPFile({
    cluster: "prod",
    instance: "relay-1",
    sessionId: "sftp-sess-2",
    machine: { asset_id: "srv-1", address: "10.1.2.3" },
    path: "/etc/hosts",
    fetchImpl: mockFetch,
  })

  assert.equal(capturedArgs.op, "read")
  assert.equal(capturedArgs.max_bytes, DEFAULT_SFTP_MAX_BYTES)
  assert.equal(file.path, "/etc/hosts")
  assert.equal(file.is_binary, false)
  assert.equal(file.text, "127.0.0.1 localhost\n")
  assert.equal(file.content_base64, btoa("127.0.0.1 localhost\n"))
})

test("SFTP and SSH error mapping translates sftp_symlink_blocked, auth_failed, and target_offline", async () => {
  const symlinkMapped = mapMachineSSHError({ message: "sftp_symlink_blocked: refusing to follow symlink /etc/mtab" }, "sftp")
  assert.equal(symlinkMapped.code, "sftp_symlink_blocked")
  assert.match(symlinkMapped.hint, /符号链接/)

  const authMapped = mapMachineSSHError({ message: "ssh: auth_failed: unable to authenticate" }, "ssh")
  assert.equal(authMapped.code, "auth_failed")
  assert.match(authMapped.hint, /认证失败/)

  const offlineMapped = mapMachineSSHError({ code: -32004, message: "target offline: prod/relay-1" }, "ssh")
  assert.equal(offlineMapped.code, "target_offline")
  assert.match(offlineMapped.hint, /中转 Agent 当前离线/)

  const loginMissingMapped = mapMachineSSHError({ message: "machine_login_not_found" }, "ssh")
  assert.equal(loginMissingMapped.code, "machine_login_not_found")
  assert.match(loginMissingMapped.hint, /尚未绑定受管 SSH 凭据/)

  const timeoutMapped = mapMachineSSHError({ message: "dial 10.0.0.10:22 timed out after 10s" }, "ssh")
  assert.equal(timeoutMapped.code, "unreachable")
  assert.match(timeoutMapped.hint, /网络不可达或 SSH 端口连接超时/)

  const symlinkFetch = async () =>
    ndjsonResponse([
      { type: "error", error: "sftp_symlink_blocked: cannot read symlink", code: -32003 },
      { type: "done" },
    ])

  await assert.rejects(
    () =>
      readMachineSFTPFile({
        cluster: "prod",
        instance: "relay-1",
        sessionId: "sftp-sess-3",
        machine: { asset_id: "srv-1", address: "10.1.2.3" },
        path: "/etc/mtab",
        fetchImpl: symlinkFetch,
      }),
    (err) => err instanceof MachineSSHError && err.code === "sftp_symlink_blocked" && /符号链接/.test(err.message),
  )

  const offlineFetch = async () =>
    ndjsonResponse([
      { type: "error", error: "target offline: prod/relay-1", code: -32004 },
      { type: "done" },
    ])

  await assert.rejects(
    () =>
      openMachineSSHTerminal({
        sessionId: "term-ssh-1",
        machine: { asset_id: "srv-1", address: "10.1.2.3", cluster: "prod", instance: "relay-1" },
        fetchImpl: offlineFetch,
      }),
    (err) => err instanceof MachineSSHError && err.code === "target_offline" && /离线/.test(err.message),
  )
})

test("openMachineSSHTerminal invokes /api/rpc doops_terminal op=open and returns terminal handle", async () => {
  let captured = null
  const mockFetch = async (url, init) => {
    captured = { url: String(url), body: JSON.parse(String(init.body)) }
    return ndjsonResponse([
      {
        type: "result",
        result: {
          content: [
            {
              type: "text",
              text: JSON.stringify({
                ok: true,
                term: "term_ssh_42",
                cursor: 0,
                alive: true,
                cols: 100,
                rows: 30,
                features: { long_poll: true },
              }),
            },
          ],
        },
      },
      { type: "done" },
    ])
  }

  const payload = await openMachineSSHTerminal({
    sessionId: "term-ssh-open-1",
    machine: { asset_id: "srv-1", address: "10.1.2.3", cluster: "prod", instance: "relay-1" },
    cols: 100,
    rows: 30,
    fetchImpl: mockFetch,
  })
  assert.equal(captured.url, "/api/rpc")
  assert.equal(captured.body.tool, "doops_terminal")
  assert.equal(captured.body.arguments.op, "open")
  assert.equal(captured.body.arguments.machine_id, "srv-1")
  assert.equal(payload.term, "term_ssh_42")
  assert.equal(payload.features?.long_poll, true)
})

test("base64 terminal byte helpers round-trip UTF-8 text cleanly", () => {
  const sample = "ls -la /var/log # 中文日志\r\n"
  const encoded = encodeTerminalBytesBase64(sample)
  const decoded = new TextDecoder().decode(decodeBase64ToUint8Array(encoded))
  assert.equal(decoded, sample)
})
