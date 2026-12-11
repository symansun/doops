package server

import (
	"errors"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestGatewayMongoCredentialUniquenessMatchesMySQL(t *testing.T) {
	models, err := gatewayMongoCollectionIndexes("credentials")
	if err != nil {
		t.Fatal(err)
	}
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

	nameKeys := []string{"credential.scope", "credential.owner_id", "credential.name"}
	if got := byName["credential_name_unique"]; !equalStrings(got, nameKeys) {
		t.Fatalf("credential_name_unique keys = %v, want %v (MySQL UNIQUE(scope, owner_id, name))", got, nameKeys)
	}
	bundleKeys := []string{"bundle.owner_id", "bundle.name"}
	if got := byName["credential_bundle_name_unique"]; !equalStrings(got, bundleKeys) {
		t.Fatalf("credential_bundle_name_unique keys = %v, want %v (MySQL UNIQUE(owner_id, name))", got, bundleKeys)
	}

	// Two owners may share a personal credential name. State is not part of the
	// MySQL key, so a revoked row still occupies (scope, owner_id, name).
	shared := "corp-helm"
	rows := []struct {
		scope, owner, name, state string
	}{
		{"personal", "usr_a", shared, "active"},
		{"personal", "usr_b", shared, "active"},
		{"personal", "usr_c", shared, "revoked"},
		{"platform", "", shared, "active"},
	}
	seen := map[string]struct{}{}
	for _, row := range rows {
		key := row.scope + "\x00" + row.owner + "\x00" + row.name
		if _, ok := seen[key]; ok {
			t.Fatalf("fixture repeats MySQL UNIQUE(scope, owner_id, name): %s", key)
		}
		seen[key] = struct{}{}
		if row.name != shared {
			t.Fatal("fixture must share the credential name across owners")
		}
	}
	if len(seen) != len(rows) {
		t.Fatalf("distinct uniqueness keys = %d, want %d", len(seen), len(rows))
	}
}

func TestMongoIndexSpecConflictDetection(t *testing.T) {
	if !mongoIndexSpecConflict(mongo.CommandError{Code: 86, Name: "IndexKeySpecsConflict"}) {
		t.Fatal("code 86 must be treated as an index spec conflict")
	}
	if !mongoIndexSpecConflict(errors.New("IndexOptionsConflict: credential_name_unique")) {
		t.Fatal("IndexOptionsConflict text must be treated as an index spec conflict")
	}
	if mongoIndexSpecConflict(errors.New("gateway_mongodb_destination_not_empty")) {
		t.Fatal("unrelated errors must not rebuild indexes")
	}
	if !mongoIndexMissing(mongo.CommandError{Code: 27, Name: "IndexNotFound"}) {
		t.Fatal("missing index must be ignored while replacing a changed spec")
	}
	name := mongoIndexOptionName(mongo.IndexModel{
		Keys:    bson.D{{Key: "credential.name", Value: 1}},
		Options: options.Index().SetName("credential_name_unique").SetUnique(true),
	})
	if name != "credential_name_unique" {
		t.Fatalf("index name = %q", name)
	}
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
