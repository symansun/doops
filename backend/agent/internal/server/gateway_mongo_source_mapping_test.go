package server

import (
	"regexp"
	"sort"
	"testing"
)

func TestGatewayMongoSourceMappingCoversNativeSchema(t *testing.T) {
	re := regexp.MustCompile(`(?i)CREATE TABLE(?: IF NOT EXISTS)?\s+` + "`?" + `([a-z][a-z0-9_]*)` + "`?")
	want := map[string]struct{}{}
	for _, match := range re.FindAllStringSubmatch(gatewayMySQLSchemaSQL, -1) {
		want[match[1]] = struct{}{}
	}
	if len(want) != 81 {
		t.Fatalf("native MySQL schema tables = %d, want 81", len(want))
	}
	if len(gatewayMongoSourceMapping) != len(want) {
		t.Fatalf("Mongo source mapping entries = %d, want %d", len(gatewayMongoSourceMapping), len(want))
	}
	for table := range want {
		collection, ok := gatewayMongoSourceMapping[table]
		if !ok {
			t.Errorf("source table %s has no Mongo aggregate mapping", table)
			continue
		}
		if _, ok := gatewayMongoAggregateCollections[collection]; !ok {
			t.Errorf("source table %s maps to unknown Mongo aggregate %s", table, collection)
		}
	}
	for table := range gatewayMongoSourceMapping {
		if _, ok := want[table]; !ok {
			t.Errorf("Mongo mapping contains unknown source table %s", table)
		}
	}
	collections := make([]string, 0, len(gatewayMongoAggregateCollections))
	for collection := range gatewayMongoAggregateCollections {
		collections = append(collections, collection)
	}
	sort.Strings(collections)
	if len(collections) != 11 {
		t.Fatalf("Mongo aggregate collections = %d (%v), want 11", len(collections), collections)
	}
}
