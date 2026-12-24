import assert from "node:assert/strict"
import test from "node:test"
import {
  buildTerminalWsUrl,
  decodeTerminalWsFrame,
  encodeTerminalWsFrame,
  TERMINAL_WS_FRAME_CONTROL,
  TERMINAL_WS_FRAME_DATA,
  TERMINAL_WS_FRAME_RESIZE,
} from "./terminal-ws.ts"

test("binary terminal WS framing encodes and decodes UTF-8 and control payloads cleanly", () => {
  const encoded = encodeTerminalWsFrame(TERMINAL_WS_FRAME_DATA, "ls -la 中文\r")
  assert.equal(encoded[0], TERMINAL_WS_FRAME_DATA)
  const decoded = decodeTerminalWsFrame(encoded)
  assert.ok(decoded)
  assert.equal(decoded.type, TERMINAL_WS_FRAME_DATA)
  assert.equal(new TextDecoder().decode(decoded.payload), "ls -la 中文\r")

  const resize = encodeTerminalWsFrame(TERMINAL_WS_FRAME_RESIZE, JSON.stringify({ cols: 120, rows: 40 }))
  const decodedResize = decodeTerminalWsFrame(resize.buffer)
  assert.ok(decodedResize)
  assert.equal(decodedResize.type, TERMINAL_WS_FRAME_RESIZE)
  assert.deepEqual(JSON.parse(new TextDecoder().decode(decodedResize.payload)), { cols: 120, rows: 40 })

  const ctrl = encodeTerminalWsFrame(TERMINAL_WS_FRAME_CONTROL, JSON.stringify({ type: "ready", term: "t1", cursor: 0 }))
  const decodedCtrl = decodeTerminalWsFrame(ctrl)
  assert.ok(decodedCtrl)
  assert.equal(decodedCtrl.type, TERMINAL_WS_FRAME_CONTROL)
  assert.equal(decodeTerminalWsFrame(new Uint8Array(0)), null)
})

test("buildTerminalWsUrl switches http/https to ws/wss and attaches ticket query param", () => {
  assert.equal(
    buildTerminalWsUrl("https://ops.example.com", "/v1/terminal/ws", "tok_123"),
    "wss://ops.example.com/v1/terminal/ws?ticket=tok_123",
  )
  assert.equal(
    buildTerminalWsUrl("http://127.0.0.1:3000", "/v1/terminal/ws", "tok_456"),
    "ws://127.0.0.1:3000/v1/terminal/ws?ticket=tok_456",
  )
})
