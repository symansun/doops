package agentserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestCleanupNativeHelmCredentialRemovesAllMatchingContexts(t *testing.T) {
	auth := NativeHelmAuth{
		URL:      "https://charts.example.test",
		Username: "user",
		Password: "synthetic-canary",
	}
	const (
		namespace    = "apps"
		credentialID = "cred_aaaaaaaaaaaaaaaaaaaaaaaa"
		grantID      = "credgrant_bbbbbbbbbbbbbbbbbbbbbbbb"
	)
	makeRequest := func(version string) CredentialMaterializeRequest {
		return CredentialMaterializeRequest{
			SessionID:      "helm-cleanup-" + version,
			CredentialID:   credentialID,
			GrantID:        grantID,
			VersionID:      version,
			CredentialType: CredentialTypeHelmRepository,
			Scope: CredentialGrantScope{
				Namespace:   namespace,
				Use:         CredentialUseHelmPull,
				HelmRelease: "app",
				HelmChart:   "https://charts.example.test/app.tgz",
			},
		}
	}
	first, err := MaterializeNativeHelmCredential(context.Background(), makeRequest("credver_cccccccccccccccccccccccc"), auth, "sha256:"+strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	second, err := MaterializeNativeHelmCredential(context.Background(), makeRequest("credver_dddddddddddddddddddddddd"), auth, "sha256:"+strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = CleanupNativeHelmCredential(CredentialCleanupRequest{
			Namespace: namespace, CredentialID: credentialID, GrantID: grantID, AnyVersion: true,
		})
	})

	cleaned, err := CleanupNativeHelmCredential(CredentialCleanupRequest{
		Namespace: namespace, CredentialID: credentialID, GrantID: grantID, AnyVersion: true,
	})
	if err != nil || !cleaned {
		t.Fatalf("cleanup = %v, %v", cleaned, err)
	}
	for _, socket := range []string{first.ContextSocket, second.ContextSocket} {
		if _, err := os.Stat(socket); !os.IsNotExist(err) {
			t.Fatalf("native Helm socket survived cleanup: %s (%v)", socket, err)
		}
	}
	nativeHelmContexts.Lock()
	defer nativeHelmContexts.Unlock()
	for _, record := range nativeHelmContexts.bySocket {
		if record.Namespace == namespace && record.CredentialID == credentialID && record.GrantID == grantID {
			t.Fatalf("matching native Helm context survived cleanup: %#v", record)
		}
	}
}

func TestAnnotateAnonymousHelmChartRejectionNamesTheMissingCredential(t *testing.T) {
	for _, tc := range []struct {
		name      string
		in        error
		anonymous bool
		want      string
	}{
		{"anonymous 401", errors.New("helm_artifact_http_401"), true, "helm_chart_requires_credential"},
		{"anonymous 403", errors.New("helm_artifact_http_403"), true, "helm_chart_requires_credential"},
		{"authenticated 401", errors.New("helm_artifact_http_401"), false, "helm_artifact_http_401"},
		{"authenticated 403", errors.New("helm_artifact_http_403"), false, "helm_artifact_http_403"},
		{"anonymous 404", errors.New("helm_artifact_http_404"), true, "helm_artifact_http_404"},
		{"anonymous 500", errors.New("helm_artifact_http_500"), true, "helm_artifact_http_500"},
		{"unreachable", errors.New("helm_repository_unavailable"), true, "helm_repository_unavailable"},
		{"invalid chart", errors.New("helm_chart_invalid"), true, "helm_chart_invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := annotateAnonymousHelmChartRejection(tc.in, tc.anonymous)
			if !strings.Contains(got.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", got.Error(), tc.want)
			}
			if !errors.Is(got, tc.in) {
				t.Fatalf("annotation dropped the original error: %v", got)
			}
			if !strings.Contains(got.Error(), tc.in.Error()) {
				t.Fatalf("error = %q, want it to keep %q", got.Error(), tc.in.Error())
			}
		})
	}
	if annotateAnonymousHelmChartRejection(nil, true) != nil {
		t.Fatal("nil must stay nil")
	}
}

func TestAnonymousHelmChartCategoryIsStable(t *testing.T) {
	err := annotateAnonymousHelmChartRejection(fmt.Errorf("helm_artifact_http_401"), true)
	category := strings.SplitN(err.Error(), ":", 2)[0]
	if category != "helm_chart_requires_credential" {
		t.Fatalf("category = %q, want helm_chart_requires_credential", category)
	}
	if !ValidCredentialErrorCategory(category) {
		t.Fatalf("category %q is not a stable error category", category)
	}
}
