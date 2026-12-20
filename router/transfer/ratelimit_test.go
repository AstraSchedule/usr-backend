package transfer

import (
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"AstraScheduleServerGo/model"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func testContext(remoteAddr, xff string) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest("GET", "/api/transfer/device/register", nil)
	req.RemoteAddr = remoteAddr
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	c.Request = req
	return c
}

func TestRateLimiterIgnoresForwardedFor(t *testing.T) {
	l := newIPRateLimiter(2, time.Minute)
	assert.True(t, l.allow(testContext("203.0.113.5:1234", "1.1.1.1")))
	assert.True(t, l.allow(testContext("203.0.113.5:5678", "2.2.2.2")))
	assert.False(t, l.allow(testContext("203.0.113.5:9999", "3.3.3.3")))
	assert.True(t, l.allow(testContext("203.0.113.6:1234", "")))
}

func TestRateLimiterTrustedProxyUsesForwardedClientIP(t *testing.T) {
	orig := model.Configs.Transfer
	t.Cleanup(func() { model.Configs.Transfer = orig })
	model.Configs.Transfer.TrustedProxies = []string{"10.0.0.0/8"}
	model.Configs.Transfer.ClientIPHeader = "X-Forwarded-For"
	l := newIPRateLimiter(1, time.Minute)
	assert.True(t, l.allow(testContext("10.0.0.1:1234", "1.1.1.1, 10.0.0.2")))
	assert.False(t, l.allow(testContext("10.0.0.3:5678", "1.1.1.1")))
	assert.True(t, l.allow(testContext("10.0.0.3:5678", "2.2.2.2")))
	// 非可信直连地址伪造 XFF 仍按直连地址计数
	assert.True(t, l.allow(testContext("203.0.113.9:1234", "9.9.9.9")))
	assert.False(t, l.allow(testContext("203.0.113.9:5555", "8.8.8.8")))
}

func TestRateLimiterAggregatesIPv6To64(t *testing.T) {
	l := newIPRateLimiter(1, time.Minute)
	assert.True(t, l.allow(testContext("[2001:db8:1:2::1]:1000", "")))
	assert.False(t, l.allow(testContext("[2001:db8:1:2::2]:2000", "")))
	assert.True(t, l.allow(testContext("[2001:db8:1:3::1]:3000", "")))
}

func TestRateLimiterBoundsEntries(t *testing.T) {
	l := newIPRateLimiter(1, time.Hour)
	for i := 0; i < maxIPEntries; i++ {
		assert.True(t, l.allow(testContext(fmt.Sprintf("198.51.%d.%d:%d", i/250, i%250, 30000+i), "")))
	}
	assert.Equal(t, maxIPEntries, len(l.entries))
	// 表满且都未过期：新来源被拒绝，表不再增长
	assert.False(t, l.allow(testContext("203.0.113.200:1", "")))
	assert.LessOrEqual(t, len(l.entries), maxIPEntries)
}

func TestRateLimiterFullTableKeepsExhaustedQuota(t *testing.T) {
	l := newIPRateLimiter(1, time.Hour)
	assert.True(t, l.allow(testContext("192.0.2.1:1", "")))
	for i := 0; i < maxIPEntries+50; i++ {
		l.allow(testContext(fmt.Sprintf("198.51.%d.%d:%d", i/250, i%250, 30000+i), ""))
	}
	// 最早耗尽配额的来源在表满后再次请求，仍应被限流，不能被挤出后重新获得配额
	assert.False(t, l.allow(testContext("192.0.2.1:2", "")))
}

func TestKeyRateLimiterAdmitsBeyondIPCapacity(t *testing.T) {
	l := newKeyRateLimiter(1, time.Hour)
	for i := 0; i < maxIPEntries+10; i++ {
		assert.True(t, l.allowKey(fmt.Sprintf("device:%d", i)), "设备 %d 的首次请求不应因其他设备而被拒绝", i)
	}
	// 每台设备的配额仍然独立生效
	assert.False(t, l.allowKey("device:0"))
}

func TestKeyRateLimiterSweepsExpiredEntries(t *testing.T) {
	l := newKeyRateLimiter(1, time.Millisecond)
	for i := 0; i < 50; i++ {
		l.allowKey(fmt.Sprintf("device:%d", i))
	}
	time.Sleep(5 * time.Millisecond)
	l.allowKey("device:new")
	assert.LessOrEqual(t, len(l.entries), 1)
}
