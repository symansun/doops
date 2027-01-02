import { formatMachineSSHEndpoint, type MachineRelayTarget, type MachineSSHRecord } from "@/lib/machines/machine-ssh"

export function MachineSSHRelayMeta({
  machine,
  machineId,
  relay,
}: {
  machine: MachineSSHRecord | null | undefined
  machineId: string
  relay: MachineRelayTarget | null
}) {
  return (
    <>
      <span className="font-mono">{formatMachineSSHEndpoint(machine, machineId)}</span>
      {relay ? (
        <span className="font-mono">
          中转 Agent：{relay.cluster}/{relay.instance}
        </span>
      ) : (
        <span>未绑定中转 Agent</span>
      )}
    </>
  )
}
