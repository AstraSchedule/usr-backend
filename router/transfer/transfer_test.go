package transfer

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"AstraScheduleServerGo/db"
	"AstraScheduleServerGo/middleware"
	"AstraScheduleServerGo/model"
	"AstraScheduleServerGo/model/dbTable"
	"AstraScheduleServerGo/testutil"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeOSS struct {
	srv     *httptest.Server
	objects map[string]int64
}

func newFakeOSS(t *testing.T) *fakeOSS {
	t.Helper()
	f := &fakeOSS{objects: map[string]int64{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/bucket/")
		size, ok := f.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.Header().Set("ETag", "\"etag-"+strconv.FormatInt(size, 10)+"\"")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func setupTransferTest(t *testing.T, oss *fakeOSS) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	testutil.InitTestDB()
	conn := db.GetDB()
	require.NoError(t, conn.AutoMigrate(
		&dbTable.TransferDevice{},
		&dbTable.TransferSession{},
		&dbTable.TransferSessionParticipant{},
		&dbTable.TransferItem{},
	))
	for _, table := range []string{"transfer_items", "transfer_session_participants", "transfer_sessions", "transfer_devices"} {
		require.NoError(t, conn.Exec("DELETE FROM "+table).Error)
	}
	model.Configs.Transfer = model.TransferConfig{
		Enabled:           true,
		RetentionDays:     14,
		SessionTTLMinutes: 10,
		MaxFileSizeMB:     10,
		MaxFilesPerSend:   5,
		Storage: model.StorageConfig{
			Endpoint:        oss.srv.URL,
			Region:          "us-east-1",
			Bucket:          "bucket",
			AccessKeyID:     "ak",
			AccessKeySecret: "sk",
			Prefix:          "transfer",
			ForcePathStyle:  true,
		},
	}
	router := gin.New()
	RegisterRoutes(router)
	return router
}

func doJSON(t *testing.T, router *gin.Engine, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(t, err)
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func decodeMap(t *testing.T, w *httptest.ResponseRecorder, wantStatus int) map[string]any {
	t.Helper()
	require.Equal(t, wantStatus, w.Code, "body=%s", w.Body.String())
	var out map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	return out
}

func registerDevice(t *testing.T, router *gin.Engine, name string) (string, string) {
	t.Helper()
	w := doJSON(t, router, http.MethodPost, "/api/transfer/device/register", "", map[string]any{"name": name})
	out := decodeMap(t, w, http.StatusOK)
	code, _ := out["code"].(string)
	token, _ := out["token"].(string)
	require.Len(t, code, 6)
	require.NotEmpty(t, token)
	return code, token
}

func TestTransferEndToEnd(t *testing.T) {
	oss := newFakeOSS(t)
	router := setupTransferTest(t, oss)

	pcCode, pcToken := registerDevice(t, router, "教室电脑")
	phoneCode, phoneToken := registerDevice(t, router, "老师手机")
	_, otherToken := registerDevice(t, router, "路人设备")
	require.NotEqual(t, pcCode, phoneCode)

	// 创建配对会话
	w := doJSON(t, router, http.MethodPost, "/api/transfer/session", pcToken, nil)
	session := decodeMap(t, w, http.StatusOK)
	sessionID := uint(session["sessionId"].(float64))
	pairCode := session["code"].(string)
	assert.Len(t, pairCode, 8)
	joinURL := session["joinUrl"].(string)
	assert.Contains(t, joinURL, "/transfer#t=")
	assert.True(t, strings.HasPrefix(session["qrDataUrl"].(string), "data:image/png;base64,"))
	ticket := joinURL[strings.Index(joinURL, "#t=")+3:]

	// 短码用小写+连字符也应可加入
	formatted := strings.ToLower(pairCode[:4]) + "-" + strings.ToLower(pairCode[4:])
	w = doJSON(t, router, http.MethodPost, "/api/transfer/session/join", phoneToken, map[string]any{"code": formatted})
	joined := decodeMap(t, w, http.StatusOK)
	assert.Equal(t, pcCode, joined["host"].(map[string]any)["code"])

	// 电脑端能看到参与者，手机端不能看到其他参与者
	w = doJSON(t, router, http.MethodGet, "/api/transfer/session/"+strconv.FormatUint(uint64(sessionID), 10), pcToken, nil)
	pcSession := decodeMap(t, w, http.StatusOK)
	assert.True(t, pcSession["active"].(bool))
	participants, ok := pcSession["participants"].([]any)
	require.True(t, ok)
	require.Len(t, participants, 1)
	assert.Equal(t, phoneCode, participants[0].(map[string]any)["code"])
	w = doJSON(t, router, http.MethodGet, "/api/transfer/session/"+strconv.FormatUint(uint64(sessionID), 10), phoneToken, nil)
	phoneSession := decodeMap(t, w, http.StatusOK)
	_, leaks := phoneSession["participants"]
	assert.False(t, leaks)
	// 第三方不能访问会话
	w = doJSON(t, router, http.MethodGet, "/api/transfer/session/"+strconv.FormatUint(uint64(sessionID), 10), otherToken, nil)
	decodeMap(t, w, http.StatusForbidden)

	// 手机显式发送给电脑
	sendBody := map[string]any{
		"sessionId":    sessionID,
		"receiverCode": pcCode,
		"files":        []map[string]any{{"name": "../evil.txt", "size": 5, "mime": "text/plain; charset=utf-8"}},
	}
	w = doJSON(t, router, http.MethodPost, "/api/transfer/items", phoneToken, sendBody)
	sent := decodeMap(t, w, http.StatusOK)
	respItems := sent["items"].([]any)
	require.Len(t, respItems, 1)
	respItem := respItems[0].(map[string]any)
	itemID := uint(respItem["id"].(float64))
	assert.Equal(t, "evil.txt", respItem["name"])
	assert.Equal(t, "PUT", respItem["method"])
	uploadURL, err := url.Parse(respItem["uploadUrl"].(string))
	require.NoError(t, err)
	assert.Equal(t, oss.srv.URL, uploadURL.Scheme+"://"+uploadURL.Host)
	key := strings.TrimPrefix(uploadURL.Path, "/bucket/")
	assert.True(t, strings.HasPrefix(key, "transfer/default/"))
	assert.NotContains(t, key, "..")
	assert.NotEmpty(t, uploadURL.Query().Get("X-Amz-Signature"))
	assert.Equal(t, "AWS4-HMAC-SHA256", uploadURL.Query().Get("X-Amz-Algorithm"))

	// 对象未上传时不能确认，也不出现在接收方列表
	w = doJSON(t, router, http.MethodPost, "/api/transfer/items/"+strconv.FormatUint(uint64(itemID), 10)+"/confirm", phoneToken, nil)
	decodeMap(t, w, http.StatusConflict)
	w = doJSON(t, router, http.MethodGet, "/api/transfer/records?box=in", pcToken, nil)
	assert.Empty(t, decodeMap(t, w, http.StatusOK)["records"].([]any))

	// 模拟 OSS 已收到 5 字节对象，确认上传
	oss.objects[key] = 5
	w = doJSON(t, router, http.MethodPost, "/api/transfer/items/"+strconv.FormatUint(uint64(itemID), 10)+"/confirm", phoneToken, nil)
	confirmed := decodeMap(t, w, http.StatusOK)
	assert.True(t, confirmed["item"].(map[string]any)["uploaded"].(bool))
	// 他人不能确认上传
	w = doJSON(t, router, http.MethodPost, "/api/transfer/items/"+strconv.FormatUint(uint64(itemID), 10)+"/confirm", otherToken, nil)
	decodeMap(t, w, http.StatusForbidden)

	// 电脑收件箱可见，手机发件箱可见，第三方不可见
	w = doJSON(t, router, http.MethodGet, "/api/transfer/records?box=in", pcToken, nil)
	pcIn := decodeMap(t, w, http.StatusOK)["records"].([]any)
	require.Len(t, pcIn, 1)
	assert.Equal(t, "in", pcIn[0].(map[string]any)["direction"])
	assert.Equal(t, phoneCode, pcIn[0].(map[string]any)["sender"].(map[string]any)["code"])
	w = doJSON(t, router, http.MethodGet, "/api/transfer/records?box=out", phoneToken, nil)
	phoneOut := decodeMap(t, w, http.StatusOK)["records"].([]any)
	require.Len(t, phoneOut, 1)
	assert.Equal(t, "out", phoneOut[0].(map[string]any)["direction"])
	w = doJSON(t, router, http.MethodGet, "/api/transfer/records", otherToken, nil)
	assert.Empty(t, decodeMap(t, w, http.StatusOK)["records"].([]any))

	// 下载签名：收发双方可用，第三方 403，未认证 401
	dlPath := "/api/transfer/items/" + strconv.FormatUint(uint64(itemID), 10) + "/download-url"
	w = doJSON(t, router, http.MethodPost, dlPath, otherToken, nil)
	decodeMap(t, w, http.StatusForbidden)
	w = doJSON(t, router, http.MethodPost, dlPath, "", nil)
	decodeMap(t, w, http.StatusUnauthorized)
	// 确认后对象被覆盖（大小/ETag 变化）时拒绝签发下载链接
	oss.objects[key] = 6
	w = doJSON(t, router, http.MethodPost, dlPath, pcToken, nil)
	decodeMap(t, w, http.StatusConflict)
	oss.objects[key] = 5
	w = doJSON(t, router, http.MethodPost, dlPath, pcToken, nil)
	dl := decodeMap(t, w, http.StatusOK)
	u, err := url.Parse(dl["url"].(string))
	require.NoError(t, err)
	assert.Equal(t, oss.srv.URL, u.Scheme+"://"+u.Host)
	assert.Equal(t, "/bucket/"+key, u.Path)
	assert.NotEmpty(t, u.Query().Get("X-Amz-Signature"))
	assert.Equal(t, "AWS4-HMAC-SHA256", u.Query().Get("X-Amz-Algorithm"))
	assert.Contains(t, u.Query().Get("response-content-disposition"), "attachment")

	// 接收方确认收到；发送方不能代替确认
	ackPath := "/api/transfer/items/" + strconv.FormatUint(uint64(itemID), 10) + "/ack"
	w = doJSON(t, router, http.MethodPost, ackPath, phoneToken, nil)
	decodeMap(t, w, http.StatusForbidden)
	w = doJSON(t, router, http.MethodPost, ackPath, pcToken, nil)
	acked := decodeMap(t, w, http.StatusOK)
	assert.True(t, acked["item"].(map[string]any)["downloaded"].(bool))

	// 电脑不能替手机结束会话；电脑结束后手机不能再加入
	deletePath := "/api/transfer/session/" + strconv.FormatUint(uint64(sessionID), 10)
	w = doJSON(t, router, http.MethodDelete, deletePath, phoneToken, nil)
	decodeMap(t, w, http.StatusForbidden)
	w = doJSON(t, router, http.MethodDelete, deletePath, pcToken, nil)
	decodeMap(t, w, http.StatusOK)
	w = doJSON(t, router, http.MethodPost, "/api/transfer/session/join", phoneToken, map[string]any{"ticket": ticket})
	decodeMap(t, w, http.StatusGone)
	w = doJSON(t, router, http.MethodPost, "/api/transfer/items", phoneToken, sendBody)
	decodeMap(t, w, http.StatusGone)

	// 超过 14 天的记录不再展示，也不再签发下载 URL
	require.NoError(t, db.GetDB().Model(&dbTable.TransferItem{}).Where("id = ?", itemID).
		Update("created_at", time.Now().Add(-15*24*time.Hour)).Error)
	w = doJSON(t, router, http.MethodGet, "/api/transfer/records", pcToken, nil)
	assert.Empty(t, decodeMap(t, w, http.StatusOK)["records"].([]any))
	w = doJSON(t, router, http.MethodPost, dlPath, pcToken, nil)
	decodeMap(t, w, http.StatusNotFound)
}

func TestTransferTicketJoinAndExpiry(t *testing.T) {
	oss := newFakeOSS(t)
	router := setupTransferTest(t, oss)
	_, pcToken := registerDevice(t, router, "电脑")
	_, phoneToken := registerDevice(t, router, "手机")
	w := doJSON(t, router, http.MethodPost, "/api/transfer/session", pcToken, nil)
	session := decodeMap(t, w, http.StatusOK)
	joinURL := session["joinUrl"].(string)
	ticket := joinURL[strings.Index(joinURL, "#t=")+3:]

	// 错误配对码 404，空请求 400
	w = doJSON(t, router, http.MethodPost, "/api/transfer/session/join", phoneToken, map[string]any{"code": "ZZZZZZZZ"})
	decodeMap(t, w, http.StatusNotFound)
	w = doJSON(t, router, http.MethodPost, "/api/transfer/session/join", phoneToken, map[string]any{})
	decodeMap(t, w, http.StatusBadRequest)

	// 过期会话用票据加入返回 410
	sessionID := uint(session["sessionId"].(float64))
	require.NoError(t, db.GetDB().Model(&dbTable.TransferSession{}).Where("id = ?", sessionID).
		Update("expires_at", time.Now().Add(-time.Minute)).Error)
	w = doJSON(t, router, http.MethodPost, "/api/transfer/session/join", phoneToken, map[string]any{"ticket": ticket})
	decodeMap(t, w, http.StatusGone)
}

func TestTransferDisabledAndH5(t *testing.T) {
	oss := newFakeOSS(t)
	router := setupTransferTest(t, oss)
	w := doJSON(t, router, http.MethodGet, "/transfer", "", nil)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "text/html")
	assert.Contains(t, w.Body.String(), "星程")

	model.Configs.Transfer.Enabled = false
	w = doJSON(t, router, http.MethodPost, "/api/transfer/device/register", "", nil)
	decodeMap(t, w, http.StatusServiceUnavailable)
	w = doJSON(t, router, http.MethodGet, "/api/transfer/records", "", nil)
	decodeMap(t, w, http.StatusServiceUnavailable)
}

func TestTransferZeroByteFileAndBodyLimit(t *testing.T) {
	oss := newFakeOSS(t)
	router := setupTransferTest(t, oss)
	pcCode, pcToken := registerDevice(t, router, "电脑")
	_, phoneToken := registerDevice(t, router, "手机")
	session := decodeMap(t, doJSON(t, router, http.MethodPost, "/api/transfer/session", pcToken, nil), http.StatusOK)
	sessionID := uint(session["sessionId"].(float64))
	decodeMap(t, doJSON(t, router, http.MethodPost, "/api/transfer/session/join", phoneToken, map[string]any{"code": session["code"]}), http.StatusOK)

	// 0 字节文件可以发送并确认
	sent := decodeMap(t, doJSON(t, router, http.MethodPost, "/api/transfer/items", phoneToken, map[string]any{
		"sessionId": sessionID, "receiverCode": pcCode,
		"files": []map[string]any{{"name": "empty.txt", "size": 0}},
	}), http.StatusOK)
	item := sent["items"].([]any)[0].(map[string]any)
	u, err := url.Parse(item["uploadUrl"].(string))
	require.NoError(t, err)
	oss.objects[strings.TrimPrefix(u.Path, "/bucket/")] = 0
	decodeMap(t, doJSON(t, router, http.MethodPost, "/api/transfer/items/"+strconv.FormatUint(uint64(item["id"].(float64)), 10)+"/confirm", phoneToken, nil), http.StatusOK)

	// 负数大小被拒绝
	decodeMap(t, doJSON(t, router, http.MethodPost, "/api/transfer/items", phoneToken, map[string]any{
		"sessionId": sessionID, "receiverCode": pcCode,
		"files": []map[string]any{{"name": "bad.txt", "size": -1}},
	}), http.StatusBadRequest)

	// 超长请求体在解码前被截断
	big := map[string]any{"code": strings.Repeat("A", maxSmallBody+1)}
	decodeMap(t, doJSON(t, router, http.MethodPost, "/api/transfer/session/join", phoneToken, big), http.StatusBadRequest)
}

func TestTransferLegacyPathDoesNotShadowSchedule(t *testing.T) {
	oss := newFakeOSS(t)
	router := setupTransferTest(t, oss)
	// 旧的 /transfer/device/me 三段路径不再由传输模块注册，留给课表路由 /:school/:grade/:class
	w := doJSON(t, router, http.MethodGet, "/transfer/device/me", "", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func doJSONHost(t *testing.T, router *gin.Engine, host, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(t, err)
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, r)
	req.Host = host
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func registerDeviceOnHost(t *testing.T, router *gin.Engine, host, name string) (string, string) {
	t.Helper()
	w := doJSONHost(t, router, host, http.MethodPost, "/api/transfer/device/register", "", map[string]any{"name": name})
	out := decodeMap(t, w, http.StatusOK)
	return out["code"].(string), out["token"].(string)
}

func TestTransferNamespaceIsolation(t *testing.T) {
	oss := newFakeOSS(t)
	setupTransferTest(t, oss)
	router := gin.New()
	router.Use(middleware.NamespaceMiddleware())
	RegisterRoutes(router)

	const hostA = "class-a.getastra.cn"
	const hostB = "class-b.getastra.cn"
	pcCodeA, pcTokenA := registerDeviceOnHost(t, router, hostA, "A电脑")
	_, phoneTokenA := registerDeviceOnHost(t, router, hostA, "A手机")
	_, tokenB := registerDeviceOnHost(t, router, hostB, "B电脑")

	w := doJSONHost(t, router, hostA, http.MethodPost, "/api/transfer/session", pcTokenA, nil)
	session := decodeMap(t, w, http.StatusOK)
	sessionID := uint(session["sessionId"].(float64))
	pairCode := session["code"].(string)
	w = doJSONHost(t, router, hostA, http.MethodPost, "/api/transfer/session/join", phoneTokenA, map[string]any{"code": pairCode})
	decodeMap(t, w, http.StatusOK)

	w = doJSONHost(t, router, hostB, http.MethodGet, "/api/transfer/records", phoneTokenA, nil)
	decodeMap(t, w, http.StatusForbidden)
	w = doJSONHost(t, router, hostB, http.MethodGet, "/api/transfer/session/"+strconv.FormatUint(uint64(sessionID), 10), tokenB, nil)
	decodeMap(t, w, http.StatusNotFound)

	w = doJSONHost(t, router, hostA, http.MethodPost, "/api/transfer/items", phoneTokenA, map[string]any{
		"sessionId":    sessionID,
		"receiverCode": pcCodeA,
		"files":        []map[string]any{{"name": "a.txt", "size": 3, "mime": "text/plain"}},
	})
	sent := decodeMap(t, w, http.StatusOK)
	item := sent["items"].([]any)[0].(map[string]any)
	itemID := uint(item["id"].(float64))
	uploadURL, err := url.Parse(item["uploadUrl"].(string))
	require.NoError(t, err)
	key := strings.TrimPrefix(uploadURL.Path, "/bucket/")
	oss.objects[key] = 3
	w = doJSONHost(t, router, hostA, http.MethodPost, "/api/transfer/items/"+strconv.FormatUint(uint64(itemID), 10)+"/confirm", phoneTokenA, nil)
	decodeMap(t, w, http.StatusOK)

	w = doJSONHost(t, router, hostB, http.MethodGet, "/api/transfer/records", tokenB, nil)
	assert.Empty(t, decodeMap(t, w, http.StatusOK)["records"].([]any))
	w = doJSONHost(t, router, hostB, http.MethodPost, "/api/transfer/items/"+strconv.FormatUint(uint64(itemID), 10)+"/download-url", tokenB, nil)
	decodeMap(t, w, http.StatusNotFound)
	w = doJSONHost(t, router, hostA, http.MethodGet, "/api/transfer/records", pcTokenA, nil)
	records := decodeMap(t, w, http.StatusOK)["records"].([]any)
	require.Len(t, records, 1)
}
