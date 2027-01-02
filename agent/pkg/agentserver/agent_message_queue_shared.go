package agentserver

const (
	GatewayMessageQueueMaxBytes = 64 << 20

	// Account for both raw and parsed data plus per-message overhead.
	GatewayMessageCopies        = 2
	GatewayMessageOverheadBytes = 1024
	gatewayMessageMaxPayload    = (GatewayMessageQueueMaxBytes - GatewayMessageOverheadBytes) / GatewayMessageCopies
)
