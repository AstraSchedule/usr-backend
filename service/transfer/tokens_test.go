package transfer

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"AstraScheduleServerGo/model"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRandomCodeAndToken(t *testing.T) {
	code, err := RandomCode(6)
	require.NoError(t, err)
	assert.Len(t, code, 6)
	for _, r := range code {
		assert.True(t, strings.ContainsRune(codeAlphabet, r), "unexpected char %q", r)
	}
	token, err := RandomToken()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(token), 40)
	seg, err := RandomKeySegment()
	require.NoError(t, err)
	assert.Len(t, seg, 32)
}

func TestNormalizeCode(t *testing.T) {
	assert.Equal(t, "7K2M9Q", NormalizeCode(" 7k2-m9q "))
	assert.Equal(t, "", NormalizeCode("  - "))
}

func TestHashSecretRequiresServerKey(t *testing.T) {
	orig := model.Configs.Secret.Token
	model.Configs.Secret.Token = ""
	t.Cleanup(func() { model.Configs.Secret.Token = orig })
	// 空密钥时不能退回硬编码常量：启用校验会阻止该配置；这里锁定它确实使用空密钥（而非回退常量）
	mac := hmac.New(sha256.New, []byte(""))
	_, _ = mac.Write([]byte("abc"))
	assert.Equal(t, hex.EncodeToString(mac.Sum(nil)), HashSecret("abc"))
	model.Configs.Secret.Token = "test-token-123"
	a := HashSecret("same-code")
	assert.Equal(t, a, HashSecret("same-code"))
	assert.NotEqual(t, a, HashSecret("other-code"))
}

func TestSanitizeFileName(t *testing.T) {
	assert.Equal(t, "passwd", SanitizeFileName("../../etc/passwd"))
	assert.Equal(t, "a_b_c_.txt", SanitizeFileName("a<b>c:.txt"))
	assert.Equal(t, "file", SanitizeFileName(".."))
	assert.Equal(t, "file", SanitizeFileName("\x00\n"))
	assert.Equal(t, "报告.pdf", SanitizeFileName("报告.pdf"))
	long := strings.Repeat("a", 300)
	assert.LessOrEqual(t, len([]rune(SanitizeFileName(long))), 180)
}

func TestSafeKeySegment(t *testing.T) {
	assert.Equal(t, "default", SafeKeySegment(""))
	assert.Equal(t, "default", SafeKeySegment("../.."))
	assert.Equal(t, "a_b", SafeKeySegment("A/B"))
}
