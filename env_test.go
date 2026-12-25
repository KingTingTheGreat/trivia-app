package env

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/joho/godotenv"
)

// withEnv swaps the package's loaded env map for the duration of a test.
func withEnv(t *testing.T, m map[string]string) {
	t.Helper()
	old := env
	env = m
	t.Cleanup(func() { env = old })
}

func TestEnvVal(t *testing.T) {
	t.Run("file value wins over process env", func(t *testing.T) {
		withEnv(t, map[string]string{"TRIVIA_TEST_KEY": "from-file"})
		t.Setenv("TRIVIA_TEST_KEY", "from-process")
		if got := EnvVal("TRIVIA_TEST_KEY"); got != "from-file" {
			t.Errorf("got %q, want from-file", got)
		}
	})
	t.Run("falls back to process env", func(t *testing.T) {
		withEnv(t, map[string]string{})
		t.Setenv("TRIVIA_TEST_KEY", "from-process")
		if got := EnvVal("TRIVIA_TEST_KEY"); got != "from-process" {
			t.Errorf("got %q, want from-process", got)
		}
	})
	t.Run("empty file value falls back to process env", func(t *testing.T) {
		withEnv(t, map[string]string{"TRIVIA_TEST_KEY": ""})
		t.Setenv("TRIVIA_TEST_KEY", "from-process")
		if got := EnvVal("TRIVIA_TEST_KEY"); got != "from-process" {
			t.Errorf("got %q, want from-process", got)
		}
	})
	t.Run("unset everywhere", func(t *testing.T) {
		withEnv(t, map[string]string{})
		os.Unsetenv("TRIVIA_TEST_UNSET")
		if got := EnvVal("TRIVIA_TEST_UNSET"); got != "" {
			t.Errorf("got %q, want empty", got)
		}
	})
	t.Run("works before LoadEnv (nil map)", func(t *testing.T) {
		withEnv(t, nil)
		t.Setenv("TRIVIA_TEST_KEY", "x")
		if got := EnvVal("TRIVIA_TEST_KEY"); got != "x" {
			t.Errorf("got %q, want x", got)
		}
	})
}

func TestGetIP(t *testing.T) {
	tests := []struct {
		name string
		ip   string // value of IP; "" means unset
		want string
	}{
		{"unset defaults to localhost", "", "http://localhost:8080"},
		{"localhost", "localhost", "http://localhost:8080"},
		{"ipv4", "192.168.1.20", "http://192.168.1.20:8080"},
		{"loopback", "127.0.0.1", "http://127.0.0.1:8080"},
		{"ipv6", "::1", "http://[::1]:8080"},
		// anything that is neither an IP nor "localhost" is returned unchanged
		{"hostname is passed through", "trivia.example.com", "trivia.example.com"},
		{"full url is passed through", "https://trivia.example.com", "https://trivia.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withEnv(t, map[string]string{"IP": tt.ip})
			t.Setenv("IP", "") // don't let the process env leak in
			t.Setenv("PORT", "")
			if got := GetIP(); got != tt.want {
				t.Errorf("GetIP() with IP=%q = %q, want %q", tt.ip, got, tt.want)
			}
		})
	}
}

func TestSet(t *testing.T) {
	withEnv(t, map[string]string{})
	Set("PASSWORD", "hunter2")
	if got := EnvVal("PASSWORD"); got != "hunter2" {
		t.Errorf("EnvVal after Set = %q", got)
	}
	Set("PASSWORD", "changed")
	if got := EnvVal("PASSWORD"); got != "changed" {
		t.Errorf("EnvVal after second Set = %q", got)
	}
}

func TestLoadEnv_ParsesEmbeddedFile(t *testing.T) {
	old := env
	t.Cleanup(func() { env = old })

	LoadEnv()
	if env == nil {
		t.Fatal("LoadEnv left the env map nil")
	}
}

func TestSave_WritesDotenvInCwd(t *testing.T) {
	withEnv(t, map[string]string{"PASSWORD": "pw", "IP": "10.0.0.1", "EXTRA": "value"})
	dir := t.TempDir()
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(wd) })

	if err := Save(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	// round trip through the file
	parsed, err := godotenv.Unmarshal(string(data))
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range env {
		if parsed[k] != want {
			t.Errorf("saved %s = %q, want %q", k, parsed[k], want)
		}
	}
}

func TestPort(t *testing.T) {
	tests := []struct {
		name    string
		file    map[string]string
		process string
		want    string
	}{
		{"default", map[string]string{}, "", "8080"},
		{"from the process environment", map[string]string{}, "9090", "9090"},
		{"from the env file", map[string]string{"PORT": "7000"}, "", "7000"},
		{"file wins over process env", map[string]string{"PORT": "7000"}, "9090", "7000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withEnv(t, tt.file)
			t.Setenv("PORT", tt.process)
			if got := Port(); got != tt.want {
				t.Errorf("Port() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGetIP_UsesConfiguredPort(t *testing.T) {
	withEnv(t, map[string]string{"IP": "192.168.1.20"})
	t.Setenv("IP", "")
	t.Setenv("PORT", "9090")
	if got, want := GetIP(), "http://192.168.1.20:9090"; got != want {
		t.Errorf("GetIP() = %q, want %q", got, want)
	}
	withEnv(t, map[string]string{})
	t.Setenv("IP", "")
	if got, want := GetIP(), "http://localhost:9090"; got != want {
		t.Errorf("GetIP() default host = %q, want %q", got, want)
	}
}
