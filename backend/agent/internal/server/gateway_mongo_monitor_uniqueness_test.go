package server

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func TestGatewayMongoDiagnosticAndAlertUniquenessMatchesMySQL(t *testing.T) {
	assets, err := gatewayMongoCollectionIndexes("assets")
	if err != nil {
		t.Fatal(err)
	}
	observations, err := gatewayMongoCollectionIndexes("observations")
	if err != nil {
		t.Fatal(err)
	}
	assetKeys := indexKeysByName(t, assets)
	observationKeys := indexKeysByName(t, observations)

	if got := assetKeys["machine_diagnostic_binding_unique"]; !equalStrings(got, []string{"binding.asset_id"}) {
		t.Fatalf("machine_diagnostic_binding_unique = %v, want binding.asset_id (MySQL PRIMARY KEY)", got)
	}
	hostField := "binding.host_" + "sha256"
	if got := assetKeys["machine_diagnostic_binding_host_unique"]; !equalStrings(got, []string{hostField}) {
		t.Fatalf("machine_diagnostic_binding_host_unique = %v, want %s (MySQL UNIQUE)", got, hostField)
	}
	if got := observationKeys["asset_monitor_alert_series_opened_unique"]; !equalStrings(got, []string{"alert.series_id", "alert.opened_ms"}) {
		t.Fatalf("opened identity = %v", got)
	}
	if got := observationKeys["asset_monitor_alert_one_open"]; !equalStrings(got, []string{"alert.series_id"}) {
		t.Fatalf("asset_monitor_alert_one_open = %v, want alert.series_id (MySQL one open row)", got)
	}
}

func indexKeysByName(t *testing.T, models []mongo.IndexModel) map[string][]string {
	t.Helper()
	byName := map[string][]string{}
	for _, model := range models {
		name := mongoIndexOptionName(model)
		if name == "" {
			continue
		}
		keys, ok := model.Keys.(bson.D)
		if !ok {
			t.Fatalf("index %s keys are %T", name, model.Keys)
		}
		fields := make([]string, 0, len(keys))
		for _, key := range keys {
			fields = append(fields, key.Key)
		}
		byName[name] = fields
	}
	return byName
}
