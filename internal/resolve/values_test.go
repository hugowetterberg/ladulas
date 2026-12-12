package resolve

import (
	"context"
	"testing"
)

// A published server's or command's configured values resolve the way an
// env file's do, one value at a time (decision BQ).
func TestValues(t *testing.T) {
	secrets := NewMemoryStore()

	if err := secrets.Put("grafana/token", "abc"); err != nil {
		t.Fatal(err)
	}

	got, err := Values(context.Background(), map[string]string{
		"Authorization": "Bearer {{local://grafana/token}}",
	}, WithSecrets(secrets))
	if err != nil {
		t.Fatal(err)
	}

	if got["Authorization"] != "Bearer abc" {
		t.Errorf("resolved to %q", got["Authorization"])
	}

	if _, err := Values(context.Background(), map[string]string{
		"X": "{{local://missing}}",
	}, WithSecrets(secrets)); err == nil {
		t.Error("a missing secret resolved")
	}
}
