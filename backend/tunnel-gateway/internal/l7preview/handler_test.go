package l7preview

import (
	"strings"
	"testing"

	"github.com/user/doops/tunnel-gateway/internal/config"
)

func TestAppLiveAndSandboxPreviewRouteSeparation(t *testing.T) {
	// 1. same-origin-sandbox mode separates /sandbox-preview (dev) and /app-live (published)
	cfgSameOrigin := config.Config{
		PublicOrigin: "https://tiantian.zjcm.edu.cn",
		RoutingMode:  config.RoutingModeSameOriginSandbox,
	}
	devURL, _, err := BuildPreviewBootstrapURLWithMount(cfgSameOrigin, "wrk_1", 5173, "/", "tok-dev", "sandbox-preview")
	if err != nil || !strings.HasPrefix(devURL, "https://tiantian.zjcm.edu.cn/sandbox-preview/__bootstrap?") {
		t.Fatalf("unexpected dev preview URL: %s err=%v", devURL, err)
	}
	liveURL, _, err := BuildPreviewBootstrapURLWithMount(cfgSameOrigin, "app-42", 3000, "/", "tok-live", "app-live")
	if err != nil || !strings.HasPrefix(liveURL, "https://tiantian.zjcm.edu.cn/app-live/__bootstrap?") {
		t.Fatalf("unexpected app-live URL: %s err=%v", liveURL, err)
	}

	rtBoot, ok := parseSameOriginSandboxRoute("/app-live/__bootstrap")
	if !ok || !rtBoot.IsBoot || rtBoot.Prefix != "/app-live" {
		t.Fatalf("expected /app-live bootstrap route, got %+v ok=%v", rtBoot, ok)
	}
	rtLive, ok := parseSameOriginSandboxRoute("/app-live/ps_0123456789abcdef0123456789abcdef/api/ping")
	if !ok || rtLive.IsBoot || rtLive.Prefix != "/app-live/ps_0123456789abcdef0123456789abcdef" || rtLive.Upstream != "/api/ping" {
		t.Fatalf("expected /app-live session route, got %+v ok=%v", rtLive, ok)
	}

	// 2. path mode separates /p/ (dev) and /app-live/p/ (published)
	cfgPath := config.Config{
		PublicOrigin: "https://preview-tiantian.zjcm.edu.cn",
		RoutingMode:  config.RoutingModePath,
	}
	livePathURL, _, err := BuildPreviewBootstrapURLWithMount(cfgPath, "app-42", 3000, "/", "tok-live", "app-live")
	if err != nil || !strings.HasPrefix(livePathURL, "https://preview-tiantian.zjcm.edu.cn/app-live/p/app-42/3000/__bootstrap?") {
		t.Fatalf("unexpected app-live path URL: %s err=%v", livePathURL, err)
	}
	rtPath, ok := parsePathRoute("/app-live/p/app-42/3000/hello")
	if !ok || rtPath.TunnelID != "app-42" || rtPath.Port != 3000 || rtPath.Prefix != "/app-live/p/app-42/3000" || rtPath.Upstream != "/hello" {
		t.Fatalf("unexpected parsed /app-live/p route: %+v ok=%v", rtPath, ok)
	}
}
