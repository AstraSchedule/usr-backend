package transfer

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"AstraScheduleServerGo/model"

	"github.com/gin-gonic/gin"
)

const maxIPEntries = 1024

// ipRateLimiter 简单的按 租户+客户端IP 固定窗口限流，用于公开注册/配对接口。
// 默认只信任直接连接的 RemoteAddr，避免伪造 X-Forwarded-For 绕过；
// 在 Nginx/CDN/Serverless 代理后部署时，配置 trusted_proxies（CIDR/IP）与可选 client_ip_header，
// 仅当直连地址属于可信代理时才解析转发头。限流键只用客户端 IP，不包含可被伪造的 Host/namespace，
// 避免轮换子域名获得新桶；同一 NAT/代理出口共享配额（阈值已按校园场景放宽）。
// ponytail: 仅内存级（与现有 LoginRateLimiter 同模式），多实例/Serverless 下只能做单实例缓解；
// 如需全局精确限流，后续接入共享存储（Redis/网关）。
type ipRateLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	entries map[string]*ipEntry
}

type ipEntry struct {
	count     int
	windowEnd time.Time
}

func newIPRateLimiter(limit int, window time.Duration) *ipRateLimiter {
	return &ipRateLimiter{limit: limit, window: window, entries: map[string]*ipEntry{}}
}

func remoteAddrHost(req *http.Request) string {
	addr := strings.TrimSpace(req.RemoteAddr)
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// clientKey 对 IPv6 按 /64 前缀聚合，避免攻击者在同一 /64 内轮换地址绕过限流。
func clientKey(ipStr string) string {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return ipStr
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	mask := net.CIDRMask(64, 128)
	return (&net.IPNet{IP: ip.Mask(mask), Mask: mask}).String()
}

func ipInTrusted(ipStr string, trusted []string) bool {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return false
	}
	for _, entry := range trusted {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			if _, network, err := net.ParseCIDR(entry); err == nil && network.Contains(ip) {
				return true
			}
			continue
		}
		if parsed := net.ParseIP(entry); parsed != nil && parsed.Equal(ip) {
			return true
		}
	}
	return false
}

func resolveClientIP(req *http.Request) string {
	remote := remoteAddrHost(req)
	trusted := model.Configs.Transfer.TrustedProxies
	if !ipInTrusted(remote, trusted) {
		return remote
	}
	headerName := strings.TrimSpace(model.Configs.Transfer.ClientIPHeader)
	if headerName == "" {
		headerName = "X-Forwarded-For"
	}
	raw := strings.TrimSpace(req.Header.Get(headerName))
	if raw == "" {
		return remote
	}
	if strings.EqualFold(headerName, "X-Forwarded-For") {
		parts := strings.Split(raw, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			candidate := strings.TrimSpace(parts[i])
			if net.ParseIP(candidate) == nil {
				continue
			}
			if !ipInTrusted(candidate, trusted) {
				return candidate
			}
		}
		return remote
	}
	if net.ParseIP(raw) != nil {
		return raw
	}
	return remote
}

func (l *ipRateLimiter) allow(c *gin.Context) bool {
	return l.allowKey(clientKey(resolveClientIP(c.Request)))
}

func (l *ipRateLimiter) allowKey(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.entries) >= maxIPEntries {
		for k, entry := range l.entries {
			if now.After(entry.windowEnd) {
				delete(l.entries, k)
			}
		}
		// 淘汰最早过期的活跃项（LRU 近似），避免随机淘汰正在限流中的 IP 导致计数被重置。
		for len(l.entries) >= maxIPEntries {
			oldestKey := ""
			var oldest time.Time
			for k, entry := range l.entries {
				if oldestKey == "" || entry.windowEnd.Before(oldest) {
					oldestKey = k
					oldest = entry.windowEnd
				}
			}
			if oldestKey == "" {
				break
			}
			delete(l.entries, oldestKey)
		}
	}
	entry, ok := l.entries[key]
	if !ok || now.After(entry.windowEnd) {
		l.entries[key] = &ipEntry{count: 1, windowEnd: now.Add(l.window)}
		return true
	}
	if entry.count >= l.limit {
		return false
	}
	entry.count++
	return true
}

var (
	registerLimiter = newIPRateLimiter(300, 10*time.Minute)
	joinLimiter     = newIPRateLimiter(600, time.Minute)
	sessionLimiter  = newIPRateLimiter(60, 10*time.Minute)
	sendLimiter     = newIPRateLimiter(120, 10*time.Minute)
)
