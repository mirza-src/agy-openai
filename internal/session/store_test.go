package session

import (
	"testing"
)

func TestStoreSaveGetDelete(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	key := Key("chat-123")

	if _, ok := store.Get(key); ok {
		t.Fatalf("expected missing session")
	}

	want := Record{
		ConversationID: "conv-abc",
		Cwd:            "/tmp/repo",
		UpdatedAt:      1700000000,
	}
	if err := store.Save(key, want); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	got, ok := store.Get(key)
	if !ok {
		t.Fatalf("expected saved session")
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	if err := store.Delete(key); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, ok := store.Get(key); ok {
		t.Fatalf("expected deleted session to be absent")
	}
}
