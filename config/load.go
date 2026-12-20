package config

import (
	"AstraScheduleServerGo/model"
	"fmt"
	"os"
	"strings"

	"github.com/sirupsen/logrus"
	"github.com/spf13/viper"
)

var configCandidates = []struct {
	path string
	typ  string
}{
	{"config.toml", "toml"},
	{"config.yaml", "yaml"},
	{"config.yml", "yaml"},
	{"config.json", "json"},
	{".env", "env"},
}

// loadConfigFile 按优先级尝试加载配置文件，返回是否成功
func loadConfigFile(v *viper.Viper, explicitPath string) bool {
	for _, c := range configCandidates {
		if _, err := os.Stat(c.path); err == nil {
			v.SetConfigFile(c.path)
			v.SetConfigType(c.typ)
			if err := v.ReadInConfig(); err != nil {
				logrus.Warnf("读取 %s 失败: %v", c.path, err)
				continue
			}
			logrus.Infof("已加载配置文件: %s", v.ConfigFileUsed())
			return true
		}
	}

	if explicitPath == "" {
		return false
	}
	if _, err := os.Stat(explicitPath); err != nil {
		return false
	}
	ext := strings.TrimPrefix(explicitPath, ".")
	if idx := strings.LastIndex(ext, "."); idx >= 0 {
		ext = ext[idx+1:]
	}
	v.SetConfigFile(explicitPath)
	v.SetConfigType(ext)
	if err := v.ReadInConfig(); err != nil {
		return false
	}
	logrus.Infof("已加载配置文件: %s", v.ConfigFileUsed())
	return true
}

func Load(path string) (*model.SrvConfig, error) {
	v := viper.New()

	v.SetEnvPrefix("ASTRA")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	loaded := loadConfigFile(v, path)
	if !loaded {
		logrus.Info("未找到配置文件，使用环境变量配置")
	}

	// 手动注入环境变量，确保 Unmarshal 能读取
	envKeys := []string{
		"apikey.apihost", "apikey.weather",
		"apikey.jwt.kid", "apikey.jwt.project_id", "apikey.jwt.private_key_pem", "apikey.jwt.expires",
		"secret.token",
		"server.host", "server.port", "server.domain",
		"db.type", "db.host", "db.port", "db.user", "db.pass", "db.name", "db.path",
		"log.debug",
		"run.serverless",
		"internal.secret",
		"transfer.enabled", "transfer.public_base_url", "transfer.retention_days",
		"transfer.session_ttl_minutes", "transfer.max_file_size_mb", "transfer.max_files_per_send",
		"transfer.storage.endpoint", "transfer.storage.region", "transfer.storage.bucket",
		"transfer.storage.access_key_id", "transfer.storage.access_key_secret", "transfer.storage.session_token",
		"transfer.storage.prefix", "transfer.storage.force_path_style",
		"transfer.trusted_proxies", "transfer.client_ip_header", "transfer.hash_secret",
	}
	for _, key := range envKeys {
		if v.GetString(key) != "" {
			v.Set(key, v.GetString(key))
		}
	}

	var cfg model.SrvConfig
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("解析配置失败: %w", err)
	}

	// trusted_proxies 支持 ASTRA_TRANSFER_TRUSTED_PROXIES 以逗号分隔的 CIDR/IP 列表形式注入
	if len(cfg.Transfer.TrustedProxies) == 0 {
		if raw := strings.TrimSpace(v.GetString("transfer.trusted_proxies")); raw != "" {
			for _, item := range strings.Split(raw, ",") {
				if item = strings.TrimSpace(item); item != "" {
					cfg.Transfer.TrustedProxies = append(cfg.Transfer.TrustedProxies, item)
				}
			}
		}
	}

	if envDomain := v.GetString("server.domain"); envDomain != "" && len(cfg.Server.Domain) <= 1 {
		parts := strings.Split(envDomain, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		cfg.Server.Domain = parts
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("配置校验失败: %w", err)
	}
	return &cfg, nil
}
