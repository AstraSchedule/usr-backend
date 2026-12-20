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
	for i := 0; i < maxIPEntries+200; i++ {
		assert.True(t, l.allow(testContext(fmt.Sprintf("198.51.%d.%d:%d", i/250, i%250, 30000+i), "")))
	}
	assert.LessOrEqual(t, len(l.entries), maxIPEntries)
}
