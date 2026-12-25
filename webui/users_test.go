package webui

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUserStoreLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	store, err := LoadUserStore(path)
	if err != nil {
		t.Fatal(err)
	}
	created, err := store.Create("Alice", true)
	if err != nil {
		t.Fatal(err)
	}
	if created.UUID == "" || created.ID == "" {
		t.Fatal("created user did not receive UUID identifiers")
	}
	if got := store.EnabledNames(); len(got) != 1 || got[0] != "Alice" {
		t.Fatalf("EnabledNames() = %#v", got)
	}
	disabled := false
	if _, err = store.Update(created.ID, nil, &disabled); err != nil {
		t.Fatal(err)
	}
	if len(store.EnabledNames()) != 0 {
		t.Fatal("disabled user remained in the managed list")
	}
	if err = store.Delete(created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadUserStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.List()) != 0 {
		t.Fatal("deleted user was loaded from disk")
	}
}

func TestUserStoreRejectsInvalidUsername(t *testing.T) {
	store, err := LoadUserStore(filepath.Join(t.TempDir(), "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Create("bad name", true); err == nil {
		t.Fatal("invalid username was accepted")
	}
}
