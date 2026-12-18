package transfer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"AstraScheduleServerGo/model"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testStorageConfig() model.StorageConfig {
	return model.StorageConfig{
		Endpoint:        "https://s3.us-east-1.amazonaws.com",
		Region:          "us-east-1",
		Bucket:          "school-files",
		AccessKeyID:     "AKIAIOSFODNN7EXAMPLE",
		AccessKeySecret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		Prefix:          "transfer",
	}
}

func TestSignUpload(t *testing.T) {
	s := NewStorageClient(testStorageConfig())
	fixed := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return fixed }
	target, err := s.SignUpload("transfer/default/abc", 1024, 10*time.Minute)
	require.NoError(t, err)
	assert.Equal(t, http.MethodPut, target.Method)
	u, err := url.Parse(target.UploadURL)
	require.NoError(t, err)
	assert.Equal(t, "https", u.Scheme)
	assert.Equal(t, "school-files.s3.us-east-1.amazonaws.com", u.Host)
	assert.Equal(t, "/transfer/default/abc", u.Path)
	q := u.Query()
	assert.Equal(t, "AWS4-HMAC-SHA256", q.Get("X-Amz-Algorithm"))
	assert.Equal(t, "AKIAIOSFODNN7EXAMPLE/20261218/us-east-1/s3/aws4_request", q.Get("X-Amz-Credential"))
	assert.Equal(t, "20261218T080000Z", q.Get("X-Amz-Date"))
	assert.Equal(t, "600", q.Get("X-Amz-Expires"))
	assert.Equal(t, "content-length;host", q.Get("X-Amz-SignedHeaders"))
	assert.Len(t, q.Get("X-Amz-Signature"), 64)
	// 声明大小变化必须改变签名
	other, err := s.SignUpload("transfer/default/abc", 2048, 10*time.Minute)
	require.NoError(t, err)
	otherURL, err := url.Parse(other.UploadURL)
	require.NoError(t, err)
	assert.NotEqual(t, q.Get("X-Amz-Signature"), otherURL.Query().Get("X-Amz-Signature"))
}

func TestSignUploadRequiresConfig(t *testing.T) {
	s := NewStorageClient(model.StorageConfig{})
	_, err := s.SignUpload("key", 1, time.Minute)
	require.Error(t, err)
}

func TestForcePathStyleAndSessionToken(t *testing.T) {
	cfg := testStorageConfig()
	cfg.Endpoint = "http://127.0.0.1:9000"
	cfg.ForcePathStyle = true
	cfg.SessionToken = "session-token"
	s := NewStorageClient(cfg)
	fixed := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return fixed }
	target, err := s.SignUpload("transfer/a", 10, time.Minute)
	require.NoError(t, err)
	u, err := url.Parse(target.UploadURL)
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:9000", u.Host)
	assert.Equal(t, "/school-files/transfer/a", u.Path)
	assert.Equal(t, "session-token", u.Query().Get("X-Amz-Security-Token"))
}

func TestSignDownloadWithFileName(t *testing.T) {
	s := NewStorageClient(testStorageConfig())
	fixed := time.Unix(1700000000, 0).UTC()
	s.now = func() time.Time { return fixed }
	rawURL, expiresAt, err := s.SignDownload("transfer/default/abc", "测试报告.txt", 10*time.Minute)
	require.NoError(t, err)
	assert.Equal(t, fixed.Add(10*time.Minute), expiresAt)
	u, err := url.Parse(rawURL)
	require.NoError(t, err)
	assert.Equal(t, "/transfer/default/abc", u.Path)
	q := u.Query()
	assert.Equal(t, "attachment; filename*=UTF-8''%E6%B5%8B%E8%AF%95%E6%8A%A5%E5%91%8A.txt", q.Get("response-content-disposition"))
	assert.NotEmpty(t, q.Get("X-Amz-Signature"))
	assert.Equal(t, "AWS4-HMAC-SHA256", q.Get("X-Amz-Algorithm"))
	plainURL, _, err := s.SignDownload("transfer/default/abc", "", 10*time.Minute)
	require.NoError(t, err)
	plain, err := url.Parse(plainURL)
	require.NoError(t, err)
	assert.NotEqual(t, q.Get("X-Amz-Signature"), plain.Query().Get("X-Amz-Signature"))
}

func TestHeadObjectPathStyle(t *testing.T) {
	var gotMethod, gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		if strings.HasSuffix(r.URL.Path, "/missing") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", "42")
		w.Header().Set("ETag", "\"etag-42\"")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	cfg := model.StorageConfig{
		Endpoint:        srv.URL,
		Region:          "us-east-1",
		Bucket:          "bucket",
		AccessKeyID:     "ak",
		AccessKeySecret: "sk",
		ForcePathStyle:  true,
	}
	s := NewStorageClient(cfg)
	size, etag, err := s.HeadObject(context.Background(), "transfer/a/b")
	require.NoError(t, err)
	assert.Equal(t, int64(42), size)
	assert.Equal(t, "etag-42", etag)
	assert.Equal(t, http.MethodHead, gotMethod)
	assert.Equal(t, "/bucket/transfer/a/b", gotPath)
	assert.Contains(t, gotQuery, "X-Amz-Signature=")
	assert.Contains(t, gotQuery, "X-Amz-Algorithm=AWS4-HMAC-SHA256")
	_, _, err = s.HeadObject(context.Background(), "missing")
	assert.ErrorIs(t, err, ErrObjectNotFound)
}
