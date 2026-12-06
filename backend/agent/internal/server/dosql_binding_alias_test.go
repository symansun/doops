package server

import (
	"context"
	"strings"
	"testing"

	"github.com/user/doops/agent/api"
)

func TestResolveDirectDoSQLBindingAcceptsUniqueBindingName(t *testing.T) {
	bindings := []api.AgentCredentialBinding{{
		Name:         "lab-cred",
		ResourceName: "lab-secret",
		Use:          "database",
	}}
	read := func(context.Context, api.AgentCredentialBinding) (map[string]string, error) {
		return map[string]string{"SPRING_DATASOURCE_URL": "jdbc:mysql://db:3306/lab_management"}, nil
	}

	got, err := resolveDirectDoSQLBinding(context.Background(), bindings, "lab-cred", read)
	if err != nil {
		t.Fatalf("resolve by binding name: %v", err)
	}
	if got.Binding.Name != "lab-cred" || got.Database != "lab_management" {
		t.Fatalf("resolved = %#v, want binding lab-cred database lab_management", got)
	}

	if _, err := resolveDirectDoSQLBinding(context.Background(), bindings, "missing", read); err == nil ||
		!strings.Contains(err.Error(), "dosql_database_not_bound") {
		t.Fatalf("unknown database error = %v, want dosql_database_not_bound", err)
	}
}

func TestResolveDirectDoSQLBindingAcceptsWorkloadAliasFromCredentialRef(t *testing.T) {
	bindings := []api.AgentCredentialBinding{{
		Name:         "app-dataservice-mysql",
		ResourceName: "caas-mysql-secret",
		Use:          "database",
	}}
	read := func(context.Context, api.AgentCredentialBinding) (map[string]string, error) {
		return map[string]string{"SPRING_DATASOURCE_URL": "jdbc:mysql://caas-mysql.caas-system:3306/middleware_platform"}, nil
	}

	got, err := resolveDirectDoSQLBinding(context.Background(), bindings, "dataservice", read)
	if err != nil {
		t.Fatalf("resolve workload alias: %v", err)
	}
	if got.Binding.Name != "app-dataservice-mysql" || got.Database != "middleware_platform" {
		t.Fatalf("resolved = %#v, want dataservice credential and middleware_platform database", got)
	}
}

func TestResolveDirectDoSQLBindingRejectsAmbiguousWorkloadAlias(t *testing.T) {
	bindings := []api.AgentCredentialBinding{
		{Name: "app-dataservice-mysql", ResourceName: "dataservice-mysql-a", Use: "database"},
		{Name: "backup-dataservice-mysql", ResourceName: "dataservice-mysql-b", Use: "database"},
	}
	read := func(context.Context, api.AgentCredentialBinding) (map[string]string, error) {
		return map[string]string{"SPRING_DATASOURCE_URL": "jdbc:mysql://db:3306/middleware_platform"}, nil
	}

	if _, err := resolveDirectDoSQLBinding(context.Background(), bindings, "dataservice", read); err == nil ||
		!strings.Contains(err.Error(), "dosql_credential_ambiguous") {
		t.Fatalf("error = %v, want dosql_credential_ambiguous", err)
	}
}

func TestResolveDirectDoSQLBindingRejectsGenericEnvTokens(t *testing.T) {
	bindings := []api.AgentCredentialBinding{{
		Name:         "prod-billing-mysql",
		ResourceName: "prod-billing-secret",
		Use:          "database",
	}}
	read := func(context.Context, api.AgentCredentialBinding) (map[string]string, error) {
		return map[string]string{"SPRING_DATASOURCE_URL": "jdbc:mysql://db:3306/billing"}, nil
	}

	for _, generic := range []string{"prod", "app", "service", "mysql"} {
		if _, err := resolveDirectDoSQLBinding(context.Background(), bindings, generic, read); err == nil ||
			!strings.Contains(err.Error(), "dosql_database_not_bound") {
			t.Fatalf("generic token %q error = %v, want dosql_database_not_bound", generic, err)
		}
	}
	got, err := resolveDirectDoSQLBinding(context.Background(), bindings, "billing", read)
	if err != nil || got.Database != "billing" {
		t.Fatalf("specific workload alias = %#v, %v", got, err)
	}
}
