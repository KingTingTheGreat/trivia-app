package server

import "testing"

func TestServerListensOnConfiguredPort(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		t.Setenv("PORT", "")
		if got := Server().Addr; got != ":8080" {
			t.Errorf("Addr = %q, want :8080", got)
		}
	})
	t.Run("PORT overrides it", func(t *testing.T) {
		t.Setenv("PORT", "9090")
		if got := Server().Addr; got != ":9090" {
			t.Errorf("Addr = %q, want :9090", got)
		}
	})
}
