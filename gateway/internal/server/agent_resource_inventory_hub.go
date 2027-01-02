package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"strings"
)

// DoWeb publishes a domain but does not report a URL scheme or route.
func siteObservationIdentity(domain string) string {
	if !agentserver.CatalogHost(domain) || !agentserver.InventoryMetadata(domain) {
		return ""
	}
	return agentserver.AgentResourceDigest(strings.ToLower(domain))
}

func manualCatalogRegistration(kind string) string {
	if kind == "site" {
		return "请在目标的网站目录核对名称、协议、域名和路径后登记"
	}
	return "请在目标的数据库目录核对名称、引擎、主机、端口和库名后登记"
}
