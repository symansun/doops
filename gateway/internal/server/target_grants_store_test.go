package server

import (
	"testing"
)

func TestUserCanUseTarget(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()

	mustUser := func(name string) string {
		t.Helper()
		user, err := store.CreateUser(name)
		if err != nil {
			t.Fatal(err)
		}
		return user.ID
	}
	exact := mustUser("exact")
	clusterWide := mustUser("cluster-wide")
	admin := mustUser("admin")
	disabled := mustUser("disabled")
	none := mustUser("none")

	for _, g := range []struct {
		user  string
		grant ScopeGrant
	}{
		{exact, ScopeGrant{Cluster: "dev", Instance: "local"}},
		{clusterWide, ScopeGrant{Cluster: "dev", Instance: "*"}},
		{disabled, ScopeGrant{Cluster: "dev", Instance: "local"}},
	} {
		if err := store.GrantUser(g.user, g.grant); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetUserAdmin(admin, true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetUserDisabled(disabled, true); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name              string
		user              string
		cluster, instance string
		want              bool
	}{
		{"exact grant matches", exact, "dev", "local", true},
		{"exact grant other instance", exact, "dev", "other", false},
		{"exact grant other cluster", exact, "prod", "local", false},
		{"instance wildcard matches", clusterWide, "dev", "any", true},
		{"instance wildcard keeps cluster", clusterWide, "prod", "any", false},
		{"admin uses every target", admin, "prod", "node", true},
		{"disabled user denied", disabled, "dev", "local", false},
		{"no grant denied", none, "dev", "local", false},
		{"empty cluster denied", exact, "", "local", false},
		{"empty instance denied", exact, "dev", "", false},
		{"empty user denied", "", "dev", "local", false},
	}
	for _, tt := range tests {
		if got := store.UserCanUseTarget(tt.user, tt.cluster, tt.instance); got != tt.want {
			t.Errorf("%s: UserCanUseTarget(%s/%s) = %v, want %v", tt.name, tt.cluster, tt.instance, got, tt.want)
		}
	}
	if store.UserIsPlatformAdmin(exact) || !store.UserIsPlatformAdmin(admin) {
		t.Fatal("admin flag must come from the user, not from target grants")
	}
}

func TestGrantUserIsIdempotent(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()
	user, err := store.CreateUser("repeat")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := store.GrantUser(user.ID, ScopeGrant{Cluster: "dev", Instance: "local"}); err != nil {
			t.Fatal(err)
		}
	}
	grants, err := store.ListGrants(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 {
		t.Fatalf("grant count = %d, want 1", len(grants))
	}
	if err := store.GrantUser("", ScopeGrant{Cluster: "dev", Instance: "local"}); err == nil {
		t.Fatal("empty user id must be rejected")
	}
}
