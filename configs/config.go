package configs

import (
	"os"
	"strconv"
	"strings"
)

// Config 系统配置结构体
type Config struct {
	Port            string
	DBDriver        string
	DBDSN           string
	DBReadMaxConns  int
	SQLiteMmapSize  int64
	SQLiteCacheSize int
}

// LoadConfig 从环境变量或默认值加载配置
func LoadConfig() *Config {
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "48082"
	}

	driver := strings.TrimSpace(os.Getenv("DB_DRIVER"))
	if driver == "" {
		driver = "sqlite"
	}

	dsn := strings.TrimSpace(os.Getenv("DB_DSN"))
	if dsn == "" {
		dsn = strings.TrimSpace(os.Getenv("DB_PATH"))
	}
	if dsn == "" {
		dsn = "/opt/yw-attendance-engine/data/yudao.db"
	}

	readConns := parseIntEnv("DB_READ_MAX_CONNS", 4)
	if readConns < 4 {
		readConns = 4
	} else if readConns > 6 {
		readConns = 6
	}

	mmapSize := parseInt64Env("SQLITE_MMAP_SIZE", 33554432) // 32 MiB default for 1 GB EC2
	cacheSize := parseIntEnv("SQLITE_CACHE_SIZE", -8000)   // 8 MiB page cache default

	return &Config{
		Port:            port,
		DBDriver:        driver,
		DBDSN:           dsn,
		DBReadMaxConns:  readConns,
		SQLiteMmapSize:  mmapSize,
		SQLiteCacheSize: cacheSize,
	}
}

func parseIntEnv(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return v
}

func parseInt64Env(key string, fallback int64) int64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return fallback
	}
	return v
}
