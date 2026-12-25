package env

import (
	_ "embed"
	"log"
	"net"
	"os"
	"strings"

	"github.com/joho/godotenv"
)

//go:embed .env
var envString string
var env map[string]string

func LoadEnv() {
	var err error
	env, err = godotenv.Unmarshal(envString)
	if err != nil {
		log.Fatal("failed to parse environment variables in .env")
	}
}

func EnvVal(key string) string {
	val := env[key]
	if val != "" {
		return val
	}
	return os.Getenv(key)
}

// DEFAULT_PORT is the port the server listens on unless PORT is set.
const DEFAULT_PORT = "8080"

// Port is the port the server listens on: PORT from .env or the environment, else 8080.
func Port() string {
	if port := EnvVal("PORT"); port != "" {
		return port
	}
	return DEFAULT_PORT
}

func GetIP() string {
	ip := EnvVal("IP")
	if ip == "" {
		ip = "localhost"
	}

	if net.ParseIP(ip) != nil || ip == "localhost" {
		ip = net.JoinHostPort(ip, Port())
		if !strings.HasPrefix(ip, "http://") && !strings.HasPrefix(ip, "https://") {
			ip = "http://" + ip
		}
	}

	return ip
}

func Set(key string, value string) {
	env[key] = value
}

func Save() error {
	return godotenv.Write(env, ".env")
}
