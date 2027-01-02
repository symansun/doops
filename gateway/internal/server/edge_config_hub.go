package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"time"
)

const (
	defaultEdgeMaxConns      = 4096
	defaultEdgeMaxConnsPerIP = 64
	defaultEdgeMaxSessions   = 8
)

func edgeHelloTimeout() time.Duration {
	return agentserver.Timeouts.EdgeHelloTimeout
}

func edgeMaxConns() int64 {
	return agentserver.PositiveEnvInt64("DOOPS_EDGE_MAX_CONNS", defaultEdgeMaxConns)
}

func edgeMaxConnsPerIP() int64 {
	return agentserver.PositiveEnvInt64("DOOPS_EDGE_MAX_CONNS_PER_IP", defaultEdgeMaxConnsPerIP)
}
