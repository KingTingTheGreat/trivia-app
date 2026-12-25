package shared

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLoadPassword(t *testing.T) {
	old := Password
	t.Cleanup(func() { Password = old })

	t.Run("loads from env", func(t *testing.T) {
		t.Setenv("PASSWORD", "s3cret")
		Password = ""
		LoadPassword()
		if Password != "s3cret" {
			t.Errorf("Password = %q", Password)
		}
	})
	t.Run("panics when unset", func(t *testing.T) {
		t.Setenv("PASSWORD", "")
		defer func() {
			if recover() == nil {
				t.Error("LoadPassword did not panic with no password configured")
			}
		}()
		LoadPassword()
	})
}

func originRequest(host string) *http.Request {
	r := httptest.NewRequest("GET", "/buzz", nil)
	r.Host = host
	return r
}

func TestUpgraderCheckOrigin(t *testing.T) {
	t.Setenv("IP", "")
	check := Upgrader.CheckOrigin

	tests := []struct {
		host string
		want bool
	}{
		{"localhost:8080", true},
		{"127.0.0.1:8080", true},
		{"localhost:9999", false},
		{"127.0.0.1:80", false},
		{"evil.example.com", false},
		{"evil.example.com:8080", false},
		{"", false},
		{"localhost", false},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			if got := check(originRequest(tt.host)); got != tt.want {
				t.Errorf("CheckOrigin(Host=%q) = %v, want %v", tt.host, got, tt.want)
			}
		})
	}
}

func TestUpgraderCheckOrigin_ConfiguredIP(t *testing.T) {
	t.Setenv("IP", "192.168.1.50")
	check := Upgrader.CheckOrigin

	if !check(originRequest("192.168.1.50:8080")) {
		t.Error("the configured IP should be an allowed host")
	}
	if check(originRequest("192.168.1.51:8080")) {
		t.Error("a different IP should be rejected")
	}
}

// env.GetIP only adds a scheme for IP addresses and "localhost", so the origin
// check has to cope with a bare hostname or a full url in IP.
func TestUpgraderCheckOrigin_HostnameAndURLIP(t *testing.T) {
	tests := []struct {
		ip       string
		allowed  string
		rejected string
	}{
		{"trivia.example.com", "trivia.example.com", "evil.example.com"},
		{"https://trivia.example.com", "trivia.example.com", "evil.example.com"},
		{"http://trivia.example.com:3000", "trivia.example.com:3000", "trivia.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.ip, func(t *testing.T) {
			t.Setenv("IP", tt.ip)
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("CheckOrigin panicked: %v", r)
				}
			}()
			if !Upgrader.CheckOrigin(originRequest(tt.allowed)) {
				t.Errorf("host %q should be allowed", tt.allowed)
			}
			if Upgrader.CheckOrigin(originRequest(tt.rejected)) {
				t.Errorf("host %q should be rejected", tt.rejected)
			}
			// the defaults still work
			if !Upgrader.CheckOrigin(originRequest("localhost:8080")) {
				t.Error("localhost:8080 should always be allowed")
			}
		})
	}
}
