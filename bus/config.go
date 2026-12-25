package bus

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
)

const configPath = "./config.json"

// defaultPort is the loopback port the bus listens on. Ports 6665-6669 are on
// the browser unsafe-port blocklist (ERR_UNSAFE_PORT) and must be avoided.
const defaultPort = 8666

// Config represents the application configuration format.
type Config struct {
	Token    string `json:"token"`
	Password string `json:"password"`
	LoginKey string `json:"login_key"`
	Port     int    `json:"port"`
}

// generateRandomToken creates a cryptographically secure 32-character token.
func generateRandomToken() string {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		log.Fatalf("cannot generate a token: %v", err)
	}
	return hex.EncodeToString(bytes)
}

// LoadConfig loads config from config.json or generates a new one.
func LoadConfig() Config {
	defaultPassword := "66666666"
	defaultLoginKey := "vip"

	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		token := generateRandomToken()
		cfg := Config{
			Token:    token,
			Password: defaultPassword,
			LoginKey: defaultLoginKey,
			Port:     defaultPort,
		}
		data, _ := json.MarshalIndent(cfg, "", "  ")
		_ = os.WriteFile(configPath, data, 0600)
		log.Printf("Generated new secure config in config.json with token: %s", token)
		return cfg
	}

	data, err := os.ReadFile(configPath)
	if err != nil {
		log.Fatalf("cannot read config.json: %v", err)
	}

	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil || cfg.Token == "" {
		// Never fall back to built-in credentials: they are in a public repository.
		log.Fatalf("config.json is damaged or has no token (%v). Repair it, or remove it to start with a new one", err)
	}

	needsSave := false
	if cfg.Password == "" {
		cfg.Password = defaultPassword
		needsSave = true
	}
	if cfg.LoginKey == "" {
		cfg.LoginKey = defaultLoginKey
		needsSave = true
	}
	if cfg.Port == 0 {
		cfg.Port = defaultPort
		needsSave = true
	}

	// Save back to config.json if there were missing fields
	if needsSave {
		data, _ = json.MarshalIndent(cfg, "", "  ")
		_ = os.WriteFile(configPath, data, 0600)
	}

	return cfg
}
