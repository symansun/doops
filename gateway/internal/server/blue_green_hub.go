package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"strings"
)

// Keep manual evidence for externally deployed sources. An install audit
// belongs only to the derived candidate, request and exact target version.
func (op doAppOperation) matchesBlueGreenAudit(event AuditEvent) bool {
	const prefix = "doops_k8s blue-green-install namespace="
	name := agentserver.BlueGreenName(op.RequestID)
	derived := op.Source != nil && op.RequestID != "" && op.Source.Service == name
	if !strings.HasPrefix(event.CommandSummary, prefix) {
		return !derived
	}
	if !derived || op.Source.Type != "kubernetes" || op.Source.Scheme != "http" || op.Source.Port != 8080 || event.Session != name {
		return false
	}
	image, ok := strings.CutPrefix(event.CommandSummary, prefix+op.Source.Namespace+" resource=deployment/"+name+" image=")
	return ok && agentserver.AppImage.MatchString(image) && strings.HasSuffix(image, ":"+op.Version)
}
