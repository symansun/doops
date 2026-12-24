import { registerHooks } from "node:module"

// @agent-cloud/agent-ui@0.4.0 imports @xterm/xterm/css/xterm.css from its
// TerminalSurface chunk. Next.js bundles CSS natively; plain Node ESM unit
// tests stub .css modules as empty exports.
registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith(".css")) {
      return { format: "module", source: "export default {};", shortCircuit: true }
    }
    return nextLoad(url, context)
  },
})
