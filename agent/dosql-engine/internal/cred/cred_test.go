package cred

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParsePayloadStructuredAndURIAndRedaction(t *testing.T) {
	canary := "CanaryDbPass!2027/xyz"
	target, err := ParsePayload(map[string]any{
		"connection_uri": "mysql://ops_ro:" + canary + "@10.0.0.8:3306/appdb?tls=preferred",
	}, "auto", "DOOPS_CRED_FILE_DB")
	if err != nil {
		t.Fatalf("ParsePayload(mysql uri): %v", err)
	}
	if target.Engine != "mysql" || target.Host != "10.0.0.8" || target.Port != 3306 || target.Database != "appdb" || target.User != "ops_ro" {
		t.Fatalf("unexpected parsed target: %+v", target)
	}
	secrets := target.SecretValues()
	redacted := Redact("dial error for "+canary+" in mysql://ops_ro:"+canary+"@10.0.0.8", secrets)
	if strings.Contains(redacted, canary) {
		t.Fatalf("canary leaked after redaction: %q", redacted)
	}

	// Go-style MySQL DSN
	dsnTarget, err := ParsePayload(map[string]any{
		"dsn": "appuser:" + canary + "@tcp(db.internal:3307)/billing?tls=skip-verify",
	}, "auto", "DOOPS_CRED_FILE_DB")
	if err != nil {
		t.Fatalf("ParsePayload(go mysql dsn): %v", err)
	}
	if dsnTarget.Engine != "mysql" || dsnTarget.Host != "db.internal" || dsnTarget.Port != 3307 || dsnTarget.Database != "billing" || dsnTarget.SSLMode != "skip-verify" {
		t.Fatalf("unexpected dsn target: %+v", dsnTarget)
	}

	// Kingbase / OpenGauss normalize to postgres
	kbTarget, err := ParsePayload(map[string]any{
		"connection_uri": "kingbase://kbuser:" + canary + "@10.0.0.9:54321/kingbase",
	}, "auto", "DOOPS_CRED_FILE_DB")
	if err != nil {
		t.Fatalf("ParsePayload(kingbase): %v", err)
	}
	if kbTarget.Engine != "postgres" || kbTarget.Port != 54321 {
		t.Fatalf("expected kingbase to normalize to postgres:54321, got %+v", kbTarget)
	}
}

func TestResolveEffectiveDatabaseReadWriteRules(t *testing.T) {
	shared := &Target{Engine: "mysql", Host: "db", Port: 3306, Database: "mysql"}
	if db, err := shared.ResolveEffectiveDatabase("orders_db", true); err != nil || db != "orders_db" {
		t.Fatalf("shared read cross-db failed: db=%q err=%v", db, err)
	}
	if _, err := shared.ResolveEffectiveDatabase("", false); err == nil {
		t.Fatal("expected write against system db 'mysql' to fail closed")
	}
	if db, err := shared.ResolveEffectiveDatabase("orders_db", false); err != nil || db != "orders_db" {
		t.Fatalf("explicit write db on shared instance failed: db=%q err=%v", db, err)
	}

	locked := &Target{Engine: "postgres", Host: "db", Port: 5432, Database: "app_a", DatabaseLocked: true}
	if _, err := locked.ResolveEffectiveDatabase("app_b", true); err == nil {
		t.Fatal("expected database override on locked credential to fail closed")
	}
	if _, err := shared.ResolveEffectiveDatabase("bad;db", true); err == nil {
		t.Fatal("expected illegal database identifier to fail closed")
	}
}

func TestLoadFromEnvReads0600File(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "env.json")
	if err := os.WriteFile(p, []byte(`{"engine":"postgres","host":"127.0.0.1","port":5432,"user":"u","password":"p","database":"demo"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOOPS_CRED_FILE_DB", p)
	target, err := LoadFromEnv("", "auto")
	if err != nil {
		t.Fatalf("LoadFromEnv: %v", err)
	}
	if target.Engine != "postgres" || target.Database != "demo" {
		t.Fatalf("unexpected target: %+v", target)
	}
}
