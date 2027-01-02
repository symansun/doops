package server

// INT-86: SetUserAdmin and SetUserPassword must treat repeating the same value
// (is_admin true twice, or a repeatable hash) as a no-op success and only
// report not-found when the user does not exist.

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func readUserIsAdmin(t *testing.T, store *testMongoStore, id string) int {
	t.Helper()
	var doc mongoUserAggregateDoc
	if err := store.Collection("users").FindOne(context.Background(), bson.D{
		{Key: "kind", Value: "user"},
		{Key: "user.id", Value: id},
	}).Decode(&doc); err != nil {
		t.Fatalf("read is_admin for %s: %v", id, err)
	}
	return doc.User.IsAdmin
}

func deleteUser(t *testing.T, store *testMongoStore, id string) {
	t.Helper()
	if _, err := store.Collection("users").DeleteOne(context.Background(), bson.D{
		{Key: "kind", Value: "user"},
		{Key: "user.id", Value: id},
	}); err != nil {
		t.Fatalf("delete user %s: %v", id, err)
	}
}

// TestSetUserAdminRepeatedCallSucceeds pins the contract:
// repeating the same is_admin value is a no-op success, and only a truly
// missing user reports "user not found".
func TestSetUserAdminRepeatedCallSucceeds(t *testing.T) {
	store := newAffectedRowsTestStore(t)
	user, err := store.CreateUser("admin-repeat")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	for i := 0; i < 2; i++ {
		if err := store.SetUserAdmin(user.ID, true); err != nil {
			t.Fatalf("SetUserAdmin(true) call %d: %v", i+1, err)
		}
	}
	if got := readUserIsAdmin(t, store, user.ID); got != 1 {
		t.Fatalf("is_admin after two SetUserAdmin(true) calls = %d, want 1", got)
	}
	for i := 0; i < 2; i++ {
		if err := store.SetUserAdmin(user.ID, false); err != nil {
			t.Fatalf("SetUserAdmin(false) call %d: %v", i+1, err)
		}
	}
	if got := readUserIsAdmin(t, store, user.ID); got != 0 {
		t.Fatalf("is_admin after two SetUserAdmin(false) calls = %d, want 0", got)
	}

	err = store.SetUserAdmin("usr_missing", true)
	if err == nil || !strings.Contains(err.Error(), "user not found") {
		t.Fatalf("SetUserAdmin of a missing user = %v, want the original \"user not found\" error", err)
	}
}

// TestSetUserPasswordRepeatedCallSucceeds pins that changing the password
// twice succeeds, that a disabled account still reports sql.ErrNoRows, and
// that a missing account keeps the same error.
func TestSetUserPasswordRepeatedCallSucceeds(t *testing.T) {
	store := newAffectedRowsTestStore(t)
	user, err := store.CreateUserWithPassword(CreateUserRequest{Name: "pw-repeat", Password: "first-password"})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := store.SetUserPassword(user.ID, "second-password"); err != nil {
			t.Fatalf("SetUserPassword call %d: %v", i+1, err)
		}
	}

	if err := store.SetUserDisabled(user.ID, true); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	if err := store.SetUserPassword(user.ID, "third-password"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("SetUserPassword for a disabled user = %v, want sql.ErrNoRows", err)
	}
	if err := store.SetUserPassword("usr_missing", "whatever"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("SetUserPassword for a missing user = %v, want sql.ErrNoRows", err)
	}
}
