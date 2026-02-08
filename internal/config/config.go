package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

type Config struct {
	RPCURL         string
	RPCTimeout     time.Duration
	ClickHouse     ClickHouseConfig
	Scanner        ScannerConfig
	API            APIConfig
	LogLevel       string
}

type ClickHouseConfig struct {
	Host     string
	Port     int
	Database string
	User     string
	Password string
}

type ScannerConfig struct {
	StartBlock        int64
	ConcurrentWorkers int
	BatchSize         int
	ScanInterval      time.Duration
}

type APIConfig struct {
	Port string
	Host string
}

func Load() (*Config, error) {
	cfg := &Config{
		RPCURL:     getEnv("RPC_URL", ""),
		RPCTimeout: parseDuration(getEnv("RPC_TIMEOUT", "30s"), 30*time.Second),
		ClickHouse: ClickHouseConfig{
			Host:     getEnv("CLICKHOUSE_HOST", "localhost"),
			Port:     parseInt(getEnv("CLICKHOUSE_PORT", "9000"), 9000),
			Database: getEnv("CLICKHOUSE_DATABASE", "tx_scanner"),
			User:     getEnv("CLICKHOUSE_USER", "default"),
			Password: getEnv("CLICKHOUSE_PASSWORD", ""),
		},
		Scanner: ScannerConfig{
			StartBlock:        parseInt64(getEnv("START_BLOCK", "1"), 1),
			ConcurrentWorkers: parseInt(getEnv("CONCURRENT_WORKERS", "10"), 10),
			BatchSize:         parseInt(getEnv("BATCH_SIZE", "100"), 100),
			ScanInterval:      parseDuration(getEnv("SCAN_INTERVAL", "5s"), 5*time.Second),
		},
		API: APIConfig{
			Port: getEnv("API_PORT", "8080"),
			Host: getEnv("API_HOST", "0.0.0.0"),
		},
		LogLevel: getEnv("LOG_LEVEL", "info"),
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

func parseInt(s string, defaultValue int) int {
	if v, err := strconv.Atoi(s); err == nil {
		return v
	}
	return defaultValue
}

func parseInt64(s string, defaultValue int64) int64 {
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		return v
	}
	return defaultValue
}

func parseDuration(s string, defaultValue time.Duration) time.Duration {
	if d, err := time.ParseDuration(s); err == nil {
		return d
	}
	return defaultValue
}

func (c *Config) Validate() error {
	if c.RPCURL == "" {
		return fmt.Errorf("RPC_URL is required")
	}
	if c.ClickHouse.Host == "" {
		return fmt.Errorf("CLICKHOUSE_HOST is required")
	}
	return nil
}
