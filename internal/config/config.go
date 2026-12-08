package config

import (
	"os"
	"strconv"
	"time"
)

type MMConfig struct {
	BaseWindow int
	Step       int
	StepEvery  time.Duration
	MaxWindow  int
	Timeout    time.Duration
	Tick       time.Duration
	MinPlayers int
	MaxPlayers int
}

type Config struct {
	ServerPort       string
	DatabaseURL      string
	JWTSecret        string
	JWTExpiration    time.Duration
	ResetBaseURL     string
	ResetTokenTTLMin time.Duration
	MM               MMConfig
	WSPingInterval   time.Duration
	WSWriteWait      time.Duration
}

func LoadConfig() *Config {
	return &Config{
		ServerPort:       getEnv("SERVER_PORT", "8080"),
		DatabaseURL:      getEnv("DATABASE_URL", "postgres://postgres:postgres@localhost:5432/durak_db?sslmode=disable"),
		JWTSecret:        getEnv("JWT_SECRET", "super-secret-durak-jwt-key-2026"),
		JWTExpiration:    getEnvAsDuration("JWT_EXPIRATION_HOURS", 24) * time.Hour,
		ResetBaseURL:     getEnv("RESET_BASE_URL", "http://localhost:8080/api/v1/auth/reset-password"),
		ResetTokenTTLMin: getEnvAsDuration("RESET_TOKEN_TTL_MINUTES", 30) * time.Minute,
		MM: MMConfig{
			BaseWindow: getEnvAsInt("MM_BASE_WINDOW", 200),
			Step:       getEnvAsInt("MM_STEP", 50),
			StepEvery:  getEnvAsDuration("MM_STEP_EVERY_SEC", 60) * time.Second,
			MaxWindow:  getEnvAsInt("MM_MAX_WINDOW", 700),
			Timeout:    getEnvAsDuration("MM_TIMEOUT_SEC", 600) * time.Second,
			Tick:       getEnvAsDuration("MM_TICK_MS", 500) * time.Millisecond,
			MinPlayers: getEnvAsInt("MM_MIN_PLAYERS", 2),
			MaxPlayers: getEnvAsInt("MM_MAX_PLAYERS", 4),
		},
		WSPingInterval: getEnvAsDuration("WS_PING_SEC", 30) * time.Second,
		WSWriteWait:    getEnvAsDuration("WS_WRITE_WAIT_SEC", 10) * time.Second,
	}
}

func getEnvAsInt(key string, defaultVal int) int {
	if valStr, ok := os.LookupEnv(key); ok {
		if val, err := strconv.Atoi(valStr); err == nil {
			return val
		}
	}
	return defaultVal
}

func getEnv(key, defaultVal string) string {
	if val, ok := os.LookupEnv(key); ok && val != "" {
		return val
	}
	return defaultVal
}

func getEnvAsDuration(key string, defaultVal int) time.Duration {
	if valStr, ok := os.LookupEnv(key); ok {
		if val, err := strconv.Atoi(valStr); err == nil {
			return time.Duration(val)
		}
	}
	return time.Duration(defaultVal)
}
