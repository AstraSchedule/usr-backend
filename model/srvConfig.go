package model

import (
	"fmt"
	"strings"
	"time"
)

type SrvConfig struct {
	APIKey   APIKeyConfig   `mapstructure:"apikey"`
	Secret   SecretConfig   `mapstructure:"secret"`
	Internal InternalConfig `mapstructure:"internal"`
	Server   ServerConfig   `mapstructure:"server"`
	Db       DbConfig       `mapstructure:"db"`
	Log      LogConfig      `mapstructure:"log"`
	Run      RunConfig      `mapstructure:"run"`
	Autorun  AutorunConfig  `mapstructure:"autorun"`
	Transfer TransferConfig `mapstructure:"transfer"`
}

type InternalConfig struct {
	Secret string `mapstructure:"secret"`
}

type APIKeyConfig struct {
	Weather string        `mapstructure:"weather"`
	APIHost string        `mapstructure:"apihost"`
	JWT     JWTAuthConfig `mapstructure:"jwt"`
}

type JWTAuthConfig struct {
	KID           string `mapstructure:"kid"`
	ProjectID     string `mapstructure:"project_id"`
	PrivateKeyPEM string `mapstructure:"private_key_pem"`
	Expires       int64  `mapstructure:"expires"`
}

type SecretConfig struct {
	Token string `mapstructure:"token"` // Basic Auth 密钥
}

type ServerConfig struct {
	Host   string   `mapstructure:"host"`
	Port   int      `mapstructure:"port"`
	Domain []string `mapstructure:"domain"` // CORS 允许的域名列表
}

type DbConfig struct {
	Type string `mapstructure:"type"`
	Host string `mapstructure:"host"`
	Port int    `mapstructure:"port"`
	User string `mapstructure:"user"`
	Pass string `mapstructure:"pass"`
	Name string `mapstructure:"name"`
	Path string `mapstructure:"path"`
}

type LogConfig struct {
	Debug bool `mapstructure:"debug"`
}

type RunConfig struct {
	Serverless bool `mapstructure:"serverless"`
}

// AutorunConfig 自动任务的维护策略
type AutorunConfig struct {
	// AutoClean 自动清理已过期的自动任务：启动时以及运行期间按间隔（24 小时）顺带清理
	AutoClean bool `mapstructure:"auto_clean"`
}

// TransferConfig 文件传输中转配置：后端只做配对、发送记录与对象存储预签名，
// 14 天后的存储类型转换交给对象存储生命周期，这里不处理归档。
type TransferConfig struct {
	Enabled           bool          `mapstructure:"enabled"`
	PublicBaseURL     string        `mapstructure:"public_base_url"`
	RetentionDays     int           `mapstructure:"retention_days"`
	SessionTTLMinutes int           `mapstructure:"session_ttl_minutes"`
	MaxFileSizeMB     int64         `mapstructure:"max_file_size_mb"`
	MaxFilesPerSend   int           `mapstructure:"max_files_per_send"`
	Storage           StorageConfig `mapstructure:"storage"`
	// TrustedProxies 为可信反向代理 CIDR/IP 列表；为空时忽略 X-Forwarded-For，只用 RemoteAddr。
	TrustedProxies []string `mapstructure:"trusted_proxies"`
	// HashSecret 设备凭证与配对码的 HMAC 密钥；留空回退 secret.token。
	HashSecret     string `mapstructure:"hash_secret"`
	ClientIPHeader string `mapstructure:"client_ip_header"`
}

// StorageConfig 为 S3 兼容对象存储配置（AWS S3 / MinIO / R2 / COS 等）。
type StorageConfig struct {
	Endpoint        string `mapstructure:"endpoint"`
	Region          string `mapstructure:"region"`
	Bucket          string `mapstructure:"bucket"`
	AccessKeyID     string `mapstructure:"access_key_id"`
	AccessKeySecret string `mapstructure:"access_key_secret"`
	SessionToken    string `mapstructure:"session_token"`
	Prefix          string `mapstructure:"prefix"`
	ForcePathStyle  bool   `mapstructure:"force_path_style"`
}

func (c TransferConfig) EffectiveRetentionDays() int {
	if c.RetentionDays <= 0 {
		return 14
	}
	return c.RetentionDays
}

func (c TransferConfig) EffectiveSessionTTL() time.Duration {
	if c.SessionTTLMinutes <= 0 {
		return 10 * time.Minute
	}
	return time.Duration(c.SessionTTLMinutes) * time.Minute
}

func (c TransferConfig) EffectiveMaxFileSizeBytes() int64 {
	if c.MaxFileSizeMB <= 0 {
		return 500 * 1024 * 1024
	}
	return c.MaxFileSizeMB * 1024 * 1024
}

func (c TransferConfig) EffectiveMaxFilesPerSend() int {
	if c.MaxFilesPerSend <= 0 {
		return 20
	}
	return c.MaxFilesPerSend
}

func (c StorageConfig) EffectivePrefix() string {
	p := strings.Trim(strings.TrimSpace(c.Prefix), "/")
	if p == "" {
		return "transfer"
	}
	return p
}

func (c TransferConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	if strings.TrimSpace(c.PublicBaseURL) != "" {
		u := strings.ToLower(strings.TrimSpace(c.PublicBaseURL))
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			return fmt.Errorf("transfer.public_base_url 必须以 http:// 或 https:// 开头")
		}
	}
	if strings.TrimSpace(c.Storage.Endpoint) == "" {
		return fmt.Errorf("transfer.storage.endpoint 不能为空")
	}
	if strings.TrimSpace(c.Storage.Region) == "" {
		return fmt.Errorf("transfer.storage.region 不能为空")
	}
	if strings.TrimSpace(c.Storage.Bucket) == "" {
		return fmt.Errorf("transfer.storage.bucket 不能为空")
	}
	if strings.TrimSpace(c.Storage.AccessKeyID) == "" || strings.TrimSpace(c.Storage.AccessKeySecret) == "" {
		return fmt.Errorf("transfer.storage.access_key_id/access_key_secret 不能为空")
	}
	return nil
}

func (c SrvConfig) WebSocketEnabled() bool {
	return !c.Run.Serverless
}

func (c SrvConfig) Validate() error {
	if c.Transfer.Enabled && strings.TrimSpace(c.Transfer.HashSecret) == "" && strings.TrimSpace(c.Secret.Token) == "" {
		return fmt.Errorf("启用 transfer 时 transfer.hash_secret 与 secret.token 不能同时为空（用于配对码/票据哈希）")
	}
	if err := c.APIKey.Validate(); err != nil {
		return err
	}
	if err := c.Db.Validate(); err != nil {
		return err
	}
	if err := c.Transfer.Validate(); err != nil {
		return err
	}
	return nil
}

func (c DbConfig) Validate() error {
	dbType := strings.ToLower(strings.TrimSpace(c.Type))
	if dbType == "" {
		dbType = "mysql"
	}

	switch dbType {
	case "mysql":
		if strings.TrimSpace(c.Host) == "" {
			return fmt.Errorf("db.host 不能为空")
		}
		if c.Port <= 0 {
			return fmt.Errorf("db.port 必须大于 0")
		}
		if strings.TrimSpace(c.User) == "" {
			return fmt.Errorf("db.user 不能为空")
		}
		if strings.TrimSpace(c.Name) == "" {
			return fmt.Errorf("db.name 不能为空")
		}
	case "sqlite":
		if strings.TrimSpace(c.Path) == "" {
			return fmt.Errorf("db.path 不能为空（sqlite 模式）")
		}
	default:
		return fmt.Errorf("db.type 仅支持 mysql 或 sqlite")
	}

	return nil
}

func (c APIKeyConfig) Validate() error {
	host := strings.TrimSpace(c.APIHost)
	expires := c.JWT.Expires

	if host == "" {
		return fmt.Errorf("apikey.apihost 不能为空")
	}

	if expires == 0 {
		expires = 900
	}
	if expires < 1 || expires > 86400 {
		return fmt.Errorf("apikey.jwt.expires 必须在 1~86400 秒之间")
	}
	return nil
}

func (c APIKeyConfig) HasAPIKey() bool {
	return strings.TrimSpace(c.Weather) != ""
}

func (c APIKeyConfig) HasJWT() bool {
	return strings.TrimSpace(c.JWT.KID) != "" &&
		strings.TrimSpace(c.JWT.ProjectID) != "" &&
		strings.TrimSpace(c.JWT.PrivateKeyPEM) != ""
}
