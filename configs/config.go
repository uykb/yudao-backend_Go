package configs

import (
	"os"
)

// Config 系统配置结构体
type Config struct {
	Port     string
	DBDriver string
	DBDSN    string
}

// LoadConfig 从环境变量或默认值加载配置
func LoadConfig() *Config {
	port := os.Getenv("PORT")
	if port == "" {
		port = "48082"
	}

	driver := os.Getenv("DB_DRIVER")
	if driver == "" {
		driver = "postgres" // 默认切换至高性能 PostgreSQL (pgx)
	}

	dsn := os.Getenv("DB_DSN")
	if dsn == "" {
		if driver == "postgres" {
			dsn = "postgres://yudao:yudao123@127.0.0.1:5432/yudao?sslmode=disable&TimeZone=Asia/Shanghai"
		} else {
			dsn = "yudao:yudao123@tcp(127.0.0.1:3306)/yudao?charset=utf8mb4&parseTime=True&loc=Asia%2FShanghai"
		}
	}

	return &Config{
		Port:     port,
		DBDriver: driver,
		DBDSN:    dsn,
	}
}
