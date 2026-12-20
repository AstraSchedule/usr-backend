package transfer

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"AstraScheduleServerGo/model"
)

var ErrObjectNotFound = errors.New("storage object not found")

// UploadTarget 是 S3 兼容对象存储的预签名 PUT 直传信息。
type UploadTarget struct {
	UploadURL string            `json:"uploadUrl"`
	Method    string            `json:"method"`
	Headers   map[string]string `json:"headers,omitempty"`
}

// StorageClient 只实现传输功能需要的三个动作：预签名 PUT、预签名 GET、预签名 HEAD。
// 使用 AWS Signature V4 查询字符串签名，兼容 AWS S3 / MinIO / Cloudflare R2 / 腾讯云 COS 等 S3 兼容服务。
// 不处理存储类型、归档或生命周期，那些全部归对象存储服务端规则管理。
type StorageClient struct {
	cfg        model.StorageConfig
	now        func() time.Time
	httpClient *http.Client
}

func NewStorageClient(cfg model.StorageConfig) *StorageClient {
	return &StorageClient{
		cfg:        cfg,
		now:        time.Now,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

func (s *StorageClient) validate() error {
	if strings.TrimSpace(s.cfg.Endpoint) == "" || strings.TrimSpace(s.cfg.Region) == "" ||
		strings.TrimSpace(s.cfg.Bucket) == "" || strings.TrimSpace(s.cfg.AccessKeyID) == "" ||
		strings.TrimSpace(s.cfg.AccessKeySecret) == "" {
		return fmt.Errorf("s3 storage config incomplete")
	}
	return nil
}

func (s *StorageClient) endpoint() (scheme, host string, err error) {
	ep := strings.TrimSpace(s.cfg.Endpoint)
	if ep == "" {
		return "", "", fmt.Errorf("storage endpoint empty")
	}
	if !strings.Contains(ep, "://") {
		ep = "https://" + ep
	}
	u, err := url.Parse(ep)
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("invalid storage endpoint")
	}
	if u.Path != "" && strings.Trim(u.Path, "/") != "" {
		return "", "", fmt.Errorf("storage endpoint must not include a path")
	}
	return u.Scheme, u.Host, nil
}

// awsURIEncode 按 SigV4 要求做 RFC3986 编码：除 A-Z a-z 0-9 - _ . ~ 外全部百分号编码。
func awsURIEncode(value string) string {
	const hexChars = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexChars[c>>4])
		b.WriteByte(hexChars[c&0x0F])
	}
	return b.String()
}

func encodeObjectKey(key string) string {
	parts := strings.Split(strings.TrimPrefix(key, "/"), "/")
	for i := range parts {
		parts[i] = awsURIEncode(parts[i])
	}
	return strings.Join(parts, "/")
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func (s *StorageClient) signingKey(date string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+s.cfg.AccessKeySecret), date)
	kRegion := hmacSHA256(kDate, s.cfg.Region)
	kService := hmacSHA256(kRegion, "s3")
	return hmacSHA256(kService, "aws4_request")
}

type presignOptions struct {
	method  string
	key     string
	extra   map[string]string
	ttl     time.Duration
	headers map[string]string
}

func (s *StorageClient) presign(opts presignOptions) (string, time.Time, error) {
	if err := s.validate(); err != nil {
		return "", time.Time{}, err
	}
	scheme, epHost, err := s.endpoint()
	if err != nil {
		return "", time.Time{}, err
	}
	if opts.ttl <= 0 {
		opts.ttl = 10 * time.Minute
	}
	if opts.ttl > 7*24*time.Hour {
		opts.ttl = 7 * 24 * time.Hour
	}
	now := s.now().UTC()
	amzDate := now.Format("20060102T150405Z")
	date := now.Format("20060102")
	scope := date + "/" + s.cfg.Region + "/s3/aws4_request"
	bucket := strings.TrimSpace(s.cfg.Bucket)
	host := epHost
	canonicalURI := "/" + encodeObjectKey(opts.key)
	if s.cfg.ForcePathStyle {
		canonicalURI = "/" + awsURIEncode(bucket) + canonicalURI
	} else {
		host = bucket + "." + epHost
	}
	headerValues := map[string]string{"host": host}
	for k, v := range opts.headers {
		headerValues[strings.ToLower(k)] = v
	}
	headerKeys := make([]string, 0, len(headerValues))
	for k := range headerValues {
		headerKeys = append(headerKeys, k)
	}
	sort.Strings(headerKeys)
	var canonicalHeadersBuf strings.Builder
	for _, k := range headerKeys {
		canonicalHeadersBuf.WriteString(k)
		canonicalHeadersBuf.WriteByte(':')
		canonicalHeadersBuf.WriteString(strings.TrimSpace(headerValues[k]))
		canonicalHeadersBuf.WriteByte('\n')
	}
	canonicalHeaders := canonicalHeadersBuf.String()
	signedHeaders := strings.Join(headerKeys, ";")
	params := map[string]string{
		"X-Amz-Algorithm":     "AWS4-HMAC-SHA256",
		"X-Amz-Credential":    s.cfg.AccessKeyID + "/" + scope,
		"X-Amz-Date":          amzDate,
		"X-Amz-Expires":       strconv.FormatInt(int64(opts.ttl/time.Second), 10),
		"X-Amz-SignedHeaders": signedHeaders,
	}
	if strings.TrimSpace(s.cfg.SessionToken) != "" {
		params["X-Amz-Security-Token"] = s.cfg.SessionToken
	}
	for k, v := range opts.extra {
		params[k] = v
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	queryParts := make([]string, 0, len(keys))
	for _, k := range keys {
		queryParts = append(queryParts, awsURIEncode(k)+"="+awsURIEncode(params[k]))
	}
	canonicalQuery := strings.Join(queryParts, "&")
	payloadHash := "UNSIGNED-PAYLOAD"
	canonicalRequest := opts.method + "\n" + canonicalURI + "\n" + canonicalQuery + "\n" + canonicalHeaders + "\n" + signedHeaders + "\n" + payloadHash
	requestHash := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(requestHash[:])
	signature := hex.EncodeToString(hmacSHA256(s.signingKey(date), stringToSign))
	finalURL := scheme + "://" + host + canonicalURI + "?" + canonicalQuery + "&X-Amz-Signature=" + signature
	return finalURL, now.Add(opts.ttl), nil
}

func (s *StorageClient) SignUpload(key string, maxBytes int64, ttl time.Duration) (*UploadTarget, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	// 允许 0 字节文件：签名 content-length: 0 即可
	if strings.TrimSpace(key) == "" || maxBytes < 0 {
		return nil, fmt.Errorf("invalid upload parameters")
	}
	// 把 content-length 纳入签名：对象存储会拒绝请求体长度与声明大小不一致的 PUT。
	// 浏览器 XHR 与桌面端会自动发送 Content-Length，无需手动设置该禁止头。
	uploadURL, _, err := s.presign(presignOptions{
		method:  http.MethodPut,
		key:     key,
		ttl:     ttl,
		headers: map[string]string{"content-length": strconv.FormatInt(maxBytes, 10)},
	})
	if err != nil {
		return nil, err
	}
	return &UploadTarget{UploadURL: uploadURL, Method: http.MethodPut}, nil
}

func (s *StorageClient) SignDownload(key, fileName string, ttl time.Duration) (string, time.Time, error) {
	if err := s.validate(); err != nil {
		return "", time.Time{}, err
	}
	if strings.TrimSpace(key) == "" {
		return "", time.Time{}, fmt.Errorf("invalid object key")
	}
	extra := map[string]string{}
	if name := strings.TrimSpace(fileName); name != "" {
		extra["response-content-disposition"] = "attachment; filename*=UTF-8''" + awsURIEncode(name)
	}
	return s.presign(presignOptions{method: http.MethodGet, key: key, extra: extra, ttl: ttl})
}

// HeadObject 用预签名 HEAD 校验上传是否真的落到对象存储，并返回对象长度与 ETag。
func (s *StorageClient) HeadObject(ctx context.Context, key string) (int64, string, error) {
	if err := s.validate(); err != nil {
		return 0, "", err
	}
	if strings.TrimSpace(key) == "" {
		return 0, "", fmt.Errorf("invalid object key")
	}
	signedURL, _, err := s.presign(presignOptions{method: http.MethodHead, key: key, ttl: 5 * time.Minute})
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, signedURL, nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	if resp.Body != nil {
		defer resp.Body.Close()
	}
	if resp.StatusCode == http.StatusNotFound {
		return 0, "", ErrObjectNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return 0, "", fmt.Errorf("storage head status %d", resp.StatusCode)
	}
	return resp.ContentLength, strings.Trim(resp.Header.Get("ETag"), "\""), nil
}
