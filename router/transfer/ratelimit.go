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
	// capacity 为表项上限；0 表示不设上限，只按窗口过期清理。
	// IP 键来自匿名请求，必须有上限；设备键只能由已注册设备产生（注册本身已按 IP 限流），
	// 设上限反而会让第 capacity+1 台正常设备在没耗尽自己配额时被拒绝。
	capacity  int
	lastSweep time.Time
}

type ipEntry struct {
	count     int
	windowEnd time.Time
}

func newIPRateLimiter(limit int, window time.Duration) *ipRateLimiter {
	return &ipRateLimiter{limit: limit, window: window, entries: map[string]*ipEntry{}, capacity: maxIPEntries}
}

// newKeyRateLimiter 用于按设备 ID 等可信键限流：不设表项上限，按窗口周期性清理过期项。
func newKeyRateLimiter(limit int, window time.Duration) *ipRateLimiter {
	return &ipRateLimiter{limit: limit, window: window, entries: map[string]*ipEntry{}}
}

func (l *ipRateLimiter) sweepExpired(now time.Time) {
	for k, e := range l.entries {
		if now.After(e.windowEnd) {
			delete(l.entries, k)
		}
	}
	l.lastSweep = now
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
	entry, ok := l.entries[key]
	if ok && !now.After(entry.windowEnd) {
		if entry.count >= l.limit {
			return false
		}
		entry.count++
		return true
	}
	// 无上限的表每个窗口清理一次过期项，避免长期运行后表无限增长
	if l.capacity == 0 && now.Sub(l.lastSweep) > l.window {
		l.sweepExpired(now)
	}
	// 新键（或已过期键）才需要处理容量：先清掉过期项；仍满时拒绝新键，
	// 绝不淘汰未过期项，避免已耗尽配额的来源被挤出后重新获得配额。
	if !ok && l.capacity > 0 && len(l.entries) >= l.capacity {
		l.sweepExpired(now)
		if len(l.entries) >= l.capacity {
			return false
		}
	}
	l.entries[key] = &ipEntry{count: 1, windowEnd: now.Add(l.window)}
	return true
}

var (
	registerLimiter = newIPRateLimiter(300, 10*time.Minute)
	joinLimiter     = newIPRateLimiter(600, time.Minute)
	sessionLimiter  = newKeyRateLimiter(60, 10*time.Minute)
	sendLimiter     = newKeyRateLimiter(120, 10*time.Minute)
)
