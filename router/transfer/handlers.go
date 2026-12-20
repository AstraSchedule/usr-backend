package transfer

import (
	_ "embed"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"AstraScheduleServerGo/db"
	"AstraScheduleServerGo/middleware"
	"AstraScheduleServerGo/model"
	"AstraScheduleServerGo/model/dbTable"
	transferSvc "AstraScheduleServerGo/service/transfer"

	"github.com/gin-gonic/gin"
	qrcode "github.com/skip2/go-qrcode"
	"gorm.io/gorm"
)

//go:embed static/index.html
var indexHTML []byte

const (
	uploadPolicyTTL = 30 * time.Minute
	// 公开/元数据 JSON 入口的请求体上限，在解码前生效，避免超长请求体占用内存
	maxSmallBody       = 4 << 10
	maxSendBody        = 64 << 10
	downloadURLTTL     = 10 * time.Minute
	maxDeviceNameRunes = 32
)

// requestNamespace 返回请求所属租户（SaaS 多租户：从 Host 头解析）。
func requestNamespace(c *gin.Context) string {
	return middleware.GetNamespace(c)
}

func transferEnabled(c *gin.Context) bool {
	if !model.Configs.Transfer.Enabled {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "transfer_disabled", "detail": "文件传输功能未启用"})
		return false
	}
	return true
}

func fail(c *gin.Context, status int, code, detail string) {
	c.JSON(status, gin.H{"error": code, "detail": detail})
}

func currentStorage() *transferSvc.StorageClient {
	return transferSvc.NewStorageClient(model.Configs.Transfer.Storage)
}

func hashToken(token string) string {
	return transferSvc.HashSecret(token)
}

func parseID(c *gin.Context) (uint, bool) {
	v, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || v == 0 {
		fail(c, http.StatusBadRequest, "bad_request", "无效的 ID")
		return 0, false
	}
	return uint(v), true
}

func deviceFromRequest(c *gin.Context) (*dbTable.TransferDevice, bool) {
	header := strings.TrimSpace(c.GetHeader("Authorization"))
	if len(header) < 7 || !strings.EqualFold(header[:7], "Bearer ") {
		fail(c, http.StatusUnauthorized, "unauthorized", "缺少设备凭证")
		return nil, false
	}
	token := strings.TrimSpace(header[7:])
	if token == "" {
		fail(c, http.StatusUnauthorized, "unauthorized", "缺少设备凭证")
		return nil, false
	}
	device, err := db.FindTransferDeviceByTokenHash(hashToken(token))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fail(c, http.StatusUnauthorized, "unauthorized", "设备凭证无效")
			return nil, false
		}
		fail(c, http.StatusInternalServerError, "db_error", "读取设备失败")
		return nil, false
	}
	if device.Namespace != requestNamespace(c) {
		fail(c, http.StatusForbidden, "forbidden", "设备不属于当前租户")
		return nil, false
	}
	if now := time.Now(); device.LastSeenAt.IsZero() || now.Sub(device.LastSeenAt) > time.Minute {
		if err := db.TouchTransferDevice(device.ID, now); err != nil {
			// 更新最近活跃时间失败不影响主流程
			c.Error(err)
		}
	}
	return device, true
}

func limitBody(c *gin.Context, n int64) {
	if c.Request.Body != nil {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, n)
	}
}

func isUniqueConstraintError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique") || strings.Contains(msg, "duplicate")
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= max {
		return string(runes)
	}
	return string(runes[:max])
}

func buildJoinURL(c *gin.Context, ticket string) string {
	base := strings.TrimRight(strings.TrimSpace(model.Configs.Transfer.PublicBaseURL), "/")
	if base == "" {
		scheme := "http"
		if c.Request.TLS != nil {
			scheme = "https"
		}
		if proto := strings.TrimSpace(strings.Split(c.GetHeader("X-Forwarded-Proto"), ",")[0]); strings.EqualFold(proto, "https") || strings.EqualFold(proto, "http") {
			scheme = strings.ToLower(proto)
		}
		base = scheme + "://" + c.Request.Host
	}
	return base + "/transfer#t=" + ticket
}

func encodeQRDataURL(content string) (string, error) {
	png, err := qrcode.Encode(content, qrcode.Medium, 512)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}

type deviceRef struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

func refOf(d *dbTable.TransferDevice) deviceRef {
	return deviceRef{Code: d.DeviceCode, Name: d.Name}
}

type registerDeviceReq struct {
	Name string `json:"name"`
}

// RegisterDevice 公开接口：首次打开传输页/桌面端时注册一台设备，返回短码和长期凭证。
func RegisterDevice(c *gin.Context) {
	if !transferEnabled(c) {
		return
	}
	maybeCleanupTransfer()
	if !registerLimiter.allow(c) {
		fail(c, http.StatusTooManyRequests, "rate_limited", "注册设备过于频繁，请稍后再试")
		return
	}
	var req registerDeviceReq
	limitBody(c, maxSmallBody)
	if c.Request.Body != nil {
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			fail(c, http.StatusBadRequest, "bad_request", "请求格式错误")
			return
		}
	}
	name := truncateRunes(req.Name, maxDeviceNameRunes)
	token, err := transferSvc.RandomToken()
	if err != nil {
		fail(c, http.StatusInternalServerError, "random_error", "生成设备凭证失败")
		return
	}
	ns := requestNamespace(c)
	now := time.Now()
	for attempt := 0; attempt < 8; attempt++ {
		code, err := transferSvc.RandomCode(6)
		if err != nil {
			fail(c, http.StatusInternalServerError, "random_error", "生成设备短码失败")
			return
		}
		device := &dbTable.TransferDevice{
			Namespace:  ns,
			DeviceCode: code,
			TokenHash:  hashToken(token),
			Name:       name,
			CreatedAt:  now,
			LastSeenAt: now,
		}
		err = db.CreateTransferDevice(device)
		if err == nil {
			c.JSON(http.StatusOK, gin.H{"code": code, "token": token, "name": name})
			return
		}
		if !isUniqueConstraintError(err) {
			fail(c, http.StatusInternalServerError, "db_error", "注册设备失败")
			return
		}
	}
	fail(c, http.StatusInternalServerError, "code_exhausted", "设备短码生成失败，请重试")
}

func GetDevice(c *gin.Context) {
	if !transferEnabled(c) {
		return
	}
	device, ok := deviceFromRequest(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, refOf(device))
}

// CreateSession 电脑端创建短期配对会话，返回二维码与人读配对码。
func CreateSession(c *gin.Context) {
	if !transferEnabled(c) {
		return
	}
	host, ok := deviceFromRequest(c)
	if !ok {
		return
	}
	maybeCleanupTransfer()
	if !sessionLimiter.allowKey("device:" + strconv.FormatUint(uint64(host.ID), 10)) {
		fail(c, http.StatusTooManyRequests, "rate_limited", "创建配对会话过于频繁，请稍后再试")
		return
	}
	ns := host.Namespace
	now := time.Now()
	cfg := model.Configs.Transfer
	var session *dbTable.TransferSession
	var ticket, code string
	created := false
	for attempt := 0; attempt < 8; attempt++ {
		var err error
		ticket, err = transferSvc.RandomToken()
		if err != nil {
			break
		}
		code, err = transferSvc.RandomCode(8)
		if err != nil {
			break
		}
		candidate := &dbTable.TransferSession{
			Namespace:    ns,
			HostDeviceID: host.ID,
			TicketHash:   hashToken(ticket),
			CodeHash:     hashToken(code),
			ExpiresAt:    now.Add(cfg.EffectiveSessionTTL()),
			CreatedAt:    now,
		}
		err = db.CreateTransferSession(candidate)
		if err == nil {
			session = candidate
			created = true
			break
		}
		if !isUniqueConstraintError(err) {
			break
		}
	}
	if !created || session == nil {
		fail(c, http.StatusInternalServerError, "session_create_failed", "创建配对会话失败")
		return
	}
	if err := db.AddTransferParticipant(session.ID, host.ID, now); err != nil {
		fail(c, http.StatusInternalServerError, "db_error", "初始化会话参与者失败")
		return
	}
	joinURL := buildJoinURL(c, ticket)
	qrDataURL, err := encodeQRDataURL(joinURL)
	if err != nil {
		fail(c, http.StatusInternalServerError, "qr_error", "生成二维码失败")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"sessionId": session.ID,
		"code":      code,
		"expiresAt": session.ExpiresAt,
		"joinUrl":   joinURL,
		"qrDataUrl": qrDataURL,
	})
}

type joinSessionReq struct {
	Ticket string `json:"ticket"`
	Code   string `json:"code"`
}

// JoinSession 手机端凭二维码票据或配对码加入会话。
func JoinSession(c *gin.Context) {
	if !transferEnabled(c) {
		return
	}
	if !joinLimiter.allow(c) {
		fail(c, http.StatusTooManyRequests, "rate_limited", "尝试配对过于频繁，请稍后再试")
		return
	}
	device, ok := deviceFromRequest(c)
	if !ok {
		return
	}
	var req joinSessionReq
	limitBody(c, maxSmallBody)
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "bad_request", "请求格式错误")
		return
	}
	ns := device.Namespace
	var session *dbTable.TransferSession
	var err error
	if strings.TrimSpace(req.Ticket) != "" {
		session, err = db.FindTransferSessionByTicketHash(ns, hashToken(strings.TrimSpace(req.Ticket)))
	} else if code := transferSvc.NormalizeCode(req.Code); code != "" {
		session, err = db.FindTransferSessionByCodeHash(ns, hashToken(code))
	} else {
		fail(c, http.StatusBadRequest, "bad_request", "缺少配对码或二维码票据")
		return
	}
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fail(c, http.StatusNotFound, "invalid_pairing", "配对码或二维码无效")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error", "查询配对会话失败")
		return
	}
	now := time.Now()
	if session.EndedAt != nil || !now.Before(session.ExpiresAt) {
		fail(c, http.StatusGone, "pairing_expired", "配对已过期，请在电脑上刷新二维码")
		return
	}
	alreadyMember, err := db.IsTransferParticipant(session.ID, device.ID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error", "校验会话参与者失败")
		return
	}
	if err := db.AddTransferParticipant(session.ID, device.ID, now); err != nil {
		fail(c, http.StatusInternalServerError, "db_error", "加入会话失败")
		return
	}
	// 写入后再确认会话仍有效，避免与 EndSession 并发时旧请求加入已结束的会话。
	// 复查遇到数据库错误时返回 500 且不动成员资格；只有确认已失效时才撤回本次新增的成员。
	fresh, err := db.FindTransferSessionByID(ns, session.ID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error", "复查配对会话失败")
		return
	}
	if !sessionActive(fresh, time.Now()) {
		if !alreadyMember {
			_ = db.RemoveTransferParticipant(session.ID, device.ID)
		}
		fail(c, http.StatusGone, "pairing_expired", "配对已过期，请在电脑上刷新二维码")
		return
	}
	host, err := db.FindTransferDeviceByID(session.HostDeviceID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error", "读取电脑设备失败")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"sessionId": session.ID,
		"expiresAt": session.ExpiresAt,
		"host":      refOf(host),
	})
}

func sessionActive(s *dbTable.TransferSession, now time.Time) bool {
	return s.EndedAt == nil && now.Before(s.ExpiresAt)
}

func GetSession(c *gin.Context) {
	if !transferEnabled(c) {
		return
	}
	device, ok := deviceFromRequest(c)
	if !ok {
		return
	}
	id, ok := parseID(c)
	if !ok {
		return
	}
	session, err := db.FindTransferSessionByID(device.Namespace, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fail(c, http.StatusNotFound, "not_found", "配对会话不存在")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error", "读取配对会话失败")
		return
	}
	participant, err := db.IsTransferParticipant(session.ID, device.ID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error", "校验会话参与者失败")
		return
	}
	if !participant {
		fail(c, http.StatusForbidden, "forbidden", "无权访问该会话")
		return
	}
	host, err := db.FindTransferDeviceByID(session.HostDeviceID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error", "读取电脑设备失败")
		return
	}
	payload := gin.H{
		"id":        session.ID,
		"active":    sessionActive(session, time.Now()),
		"expiresAt": session.ExpiresAt,
		"host":      refOf(host),
	}
	if device.ID == session.HostDeviceID {
		devices, err := db.ListTransferParticipants(session.ID)
		if err != nil {
			fail(c, http.StatusInternalServerError, "db_error", "读取参与者失败")
			return
		}
		participants := make([]gin.H, 0, len(devices))
		for i := range devices {
			if devices[i].ID == session.HostDeviceID {
				continue
			}
			participants = append(participants, gin.H{
				"code":       devices[i].DeviceCode,
				"name":       devices[i].Name,
				"lastSeenAt": devices[i].LastSeenAt,
			})
		}
		payload["participants"] = participants
	}
	c.JSON(http.StatusOK, payload)
}

func EndSession(c *gin.Context) {
	if !transferEnabled(c) {
		return
	}
	device, ok := deviceFromRequest(c)
	if !ok {
		return
	}
	id, ok := parseID(c)
	if !ok {
		return
	}
	session, err := db.FindTransferSessionByID(device.Namespace, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fail(c, http.StatusNotFound, "not_found", "配对会话不存在")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error", "读取配对会话失败")
		return
	}
	if session.HostDeviceID != device.ID {
		fail(c, http.StatusForbidden, "forbidden", "只有创建会话的设备可以结束配对")
		return
	}
	if err := db.EndTransferSession(device.Namespace, session.ID, time.Now()); err != nil {
		fail(c, http.StatusInternalServerError, "db_error", "结束会话失败")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

type sendFileInput struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Mime string `json:"mime"`
}

type sendItemsReq struct {
	SessionID    uint            `json:"sessionId"`
	ReceiverCode string          `json:"receiverCode"`
	Files        []sendFileInput `json:"files"`
}

type uploadItemResp struct {
	ID        uint              `json:"id"`
	Name      string            `json:"name"`
	Size      int64             `json:"size"`
	UploadURL string            `json:"uploadUrl"`
	Method    string            `json:"method"`
	Headers   map[string]string `json:"headers,omitempty"`
}

// SendItems 显式发送：发送方指定接收方和文件清单，服务端创建记录并签发 S3 兼容预签名 PUT 直传地址。
func SendItems(c *gin.Context) {
	if !transferEnabled(c) {
		return
	}
	sender, ok := deviceFromRequest(c)
	if !ok {
		return
	}
	maybeCleanupTransfer()
	if !sendLimiter.allowKey("device:" + strconv.FormatUint(uint64(sender.ID), 10)) {
		fail(c, http.StatusTooManyRequests, "rate_limited", "发送文件过于频繁，请稍后再试")
		return
	}
	var req sendItemsReq
	limitBody(c, maxSendBody)
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "bad_request", "请求格式错误")
		return
	}
	cfg := model.Configs.Transfer
	if req.SessionID == 0 || strings.TrimSpace(req.ReceiverCode) == "" {
		fail(c, http.StatusBadRequest, "bad_request", "缺少会话或接收方")
		return
	}
	maxFiles := cfg.EffectiveMaxFilesPerSend()
	if len(req.Files) == 0 || len(req.Files) > maxFiles {
		fail(c, http.StatusBadRequest, "bad_request", "文件数量超出限制")
		return
	}
	ns := sender.Namespace
	receiverCode := transferSvc.NormalizeCode(req.ReceiverCode)
	receiver, err := db.FindTransferDeviceByCode(ns, receiverCode)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fail(c, http.StatusNotFound, "receiver_not_found", "接收设备不存在")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error", "读取接收设备失败")
		return
	}
	if receiver.ID == sender.ID {
		fail(c, http.StatusBadRequest, "bad_request", "不能发送给自己")
		return
	}
	session, err := db.FindTransferSessionByID(ns, req.SessionID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fail(c, http.StatusNotFound, "session_not_found", "配对会话不存在")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error", "读取配对会话失败")
		return
	}
	if !sessionActive(session, time.Now()) {
		fail(c, http.StatusGone, "pairing_expired", "配对已过期，请在电脑上刷新二维码")
		return
	}
	for _, id := range []uint{sender.ID, receiver.ID} {
		participant, err := db.IsTransferParticipant(session.ID, id)
		if err != nil {
			fail(c, http.StatusInternalServerError, "db_error", "校验会话参与者失败")
			return
		}
		if !participant {
			fail(c, http.StatusForbidden, "forbidden", "发送方或接收方不在当前配对会话中")
			return
		}
	}
	maxBytes := cfg.EffectiveMaxFileSizeBytes()
	now := time.Now()
	storageClient := currentStorage()
	items := make([]dbTable.TransferItem, 0, len(req.Files))
	respItems := make([]uploadItemResp, 0, len(req.Files))
	for _, f := range req.Files {
		if f.Size < 0 {
			fail(c, http.StatusBadRequest, "bad_request", "文件大小无效")
			return
		}
		if f.Size > maxBytes {
			fail(c, http.StatusBadRequest, "file_too_large", "单个文件大小超出限制")
			return
		}
		name := transferSvc.SanitizeFileName(f.Name)
		seg, err := transferSvc.RandomKeySegment()
		if err != nil {
			fail(c, http.StatusInternalServerError, "random_error", "生成文件标识失败")
			return
		}
		key := cfg.Storage.EffectivePrefix() + "/" + transferSvc.SafeKeySegment(ns) + "/" + now.UTC().Format("20060102") + "/" + seg
		creds, err := storageClient.SignUpload(key, f.Size, uploadPolicyTTL)
		if err != nil {
			fail(c, http.StatusBadGateway, "storage_sign_failed", "生成上传凭证失败")
			return
		}
		mime := truncateRunes(f.Mime, 128)
		items = append(items, dbTable.TransferItem{
			Namespace:        ns,
			SessionID:        session.ID,
			SenderDeviceID:   sender.ID,
			ReceiverDeviceID: receiver.ID,
			ObjectKey:        key,
			FileName:         name,
			Size:             f.Size,
			MimeType:         mime,
			CreatedAt:        now,
		})
		respItems = append(respItems, uploadItemResp{
			Name:      name,
			Size:      f.Size,
			UploadURL: creds.UploadURL,
			Method:    creds.Method,
			Headers:   creds.Headers,
		})
	}
	// 写入前再确认会话仍有效，缩小与 EndSession 并发的窗口
	if fresh, err := db.FindTransferSessionByID(ns, session.ID); err != nil || !sessionActive(fresh, time.Now()) {
		fail(c, http.StatusGone, "pairing_expired", "配对已过期，请在电脑上刷新二维码")
		return
	}
	if err := db.CreateTransferItems(items); err != nil {
		fail(c, http.StatusInternalServerError, "db_error", "创建发送记录失败")
		return
	}
	for i := range respItems {
		respItems[i].ID = items[i].ID
	}
	c.JSON(http.StatusOK, gin.H{"items": respItems})
}

func itemSummary(item *dbTable.TransferItem) gin.H {
	return gin.H{
		"id":         item.ID,
		"name":       item.FileName,
		"size":       item.Size,
		"uploaded":   item.Uploaded,
		"downloaded": item.Downloaded,
	}
}

// ConfirmItem 发送方直传对象存储后调用，后端 HEAD 校验对象存在与大小一致。
func ConfirmItem(c *gin.Context) {
	if !transferEnabled(c) {
		return
	}
	device, ok := deviceFromRequest(c)
	if !ok {
		return
	}
	id, ok := parseID(c)
	if !ok {
		return
	}
	item, err := db.FindTransferItem(device.Namespace, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fail(c, http.StatusNotFound, "not_found", "发送记录不存在")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error", "读取发送记录失败")
		return
	}
	if item.SenderDeviceID != device.ID {
		fail(c, http.StatusForbidden, "forbidden", "只有发送方可以确认上传")
		return
	}
	if item.Uploaded {
		c.JSON(http.StatusOK, gin.H{"item": itemSummary(item)})
		return
	}
	size, etag, err := currentStorage().HeadObject(c.Request.Context(), item.ObjectKey)
	if err != nil {
		if errors.Is(err, transferSvc.ErrObjectNotFound) {
			fail(c, http.StatusConflict, "upload_not_found", "文件尚未上传到对象存储")
			return
		}
		fail(c, http.StatusBadGateway, "storage_verify_failed", "校验对象存储对象失败")
		return
	}
	if size != item.Size {
		fail(c, http.StatusBadRequest, "size_mismatch", "文件大小与发送声明不一致")
		return
	}
	now := time.Now()
	updated, err := db.MarkTransferItemUploaded(device.Namespace, item.ID, etag, now)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error", "确认上传失败")
		return
	}
	if !updated {
		// 并发确认已先完成：沿用首次写入的 ETag，不覆盖。
		// 复读失败时返回 500，不能把读到的旧快照（uploaded=false）当成功结果返回。
		latest, err := db.FindTransferItem(device.Namespace, item.ID)
		if err != nil {
			fail(c, http.StatusInternalServerError, "db_error", "读取确认结果失败")
			return
		}
		c.JSON(http.StatusOK, gin.H{"item": itemSummary(latest)})
		return
	}
	item.Uploaded = true
	item.ETag = etag
	item.UploadedAt = &now
	c.JSON(http.StatusOK, gin.H{"item": itemSummary(item)})
}

// DownloadURL 为发送方或接收方签发短期对象存储直下 URL；14 天前的记录不再提供。
func DownloadURL(c *gin.Context) {
	if !transferEnabled(c) {
		return
	}
	device, ok := deviceFromRequest(c)
	if !ok {
		return
	}
	id, ok := parseID(c)
	if !ok {
		return
	}
	item, err := db.FindTransferItem(device.Namespace, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fail(c, http.StatusNotFound, "not_found", "发送记录不存在")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error", "读取发送记录失败")
		return
	}
	if item.SenderDeviceID != device.ID && item.ReceiverDeviceID != device.ID {
		fail(c, http.StatusForbidden, "forbidden", "无权访问该文件")
		return
	}
	if !item.Uploaded {
		fail(c, http.StatusConflict, "upload_not_complete", "文件尚未上传完成")
		return
	}
	since := time.Now().Add(-time.Duration(model.Configs.Transfer.EffectiveRetentionDays()) * 24 * time.Hour)
	if item.CreatedAt.Before(since) {
		fail(c, http.StatusNotFound, "record_expired", "文件记录已超过保留期")
		return
	}
	// 复用预签名 PUT URL 可能在确认后覆盖对象；每次签发下载链接前重新校验大小与 ETag。
	// ponytail: 下载请求校验与对象 GET 之间仍有短竞态（PUT URL 确认后仍有效 30 分钟）；
	// 如需强一致不可变对象，后续可在确认时 CopyObject 到仅服务端可写的 final key。
	size, etag, headErr := currentStorage().HeadObject(c.Request.Context(), item.ObjectKey)
	if headErr != nil {
		if errors.Is(headErr, transferSvc.ErrObjectNotFound) {
			fail(c, http.StatusConflict, "upload_not_found", "文件尚未上传到对象存储")
			return
		}
		fail(c, http.StatusBadGateway, "storage_verify_failed", "校验对象存储对象失败")
		return
	}
	if size != item.Size || (item.ETag != "" && etag != item.ETag) {
		fail(c, http.StatusConflict, "object_changed", "文件在上传后发生变化，请重新发送")
		return
	}
	url, expiresAt, err := currentStorage().SignDownload(item.ObjectKey, item.FileName, downloadURLTTL)
	if err != nil {
		fail(c, http.StatusBadGateway, "storage_sign_failed", "生成下载链接失败")
		return
	}
	c.JSON(http.StatusOK, gin.H{"url": url, "expiresAt": expiresAt, "name": item.FileName, "size": item.Size})
}

func AckItem(c *gin.Context) {
	if !transferEnabled(c) {
		return
	}
	device, ok := deviceFromRequest(c)
	if !ok {
		return
	}
	id, ok := parseID(c)
	if !ok {
		return
	}
	item, err := db.FindTransferItem(device.Namespace, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fail(c, http.StatusNotFound, "not_found", "发送记录不存在")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error", "读取发送记录失败")
		return
	}
	if item.ReceiverDeviceID != device.ID {
		fail(c, http.StatusForbidden, "forbidden", "只有接收方可以确认收到文件")
		return
	}
	if !item.Uploaded {
		fail(c, http.StatusConflict, "upload_not_complete", "文件尚未上传完成")
		return
	}
	now := time.Now()
	if err := db.MarkTransferItemDownloaded(device.Namespace, item.ID, now); err != nil {
		fail(c, http.StatusInternalServerError, "db_error", "确认接收失败")
		return
	}
	item.Downloaded = true
	item.DownloadedAt = &now
	c.JSON(http.StatusOK, gin.H{"item": itemSummary(item)})
}

// ListRecords 返回设备自己的收件/发件记录；仅按 14 天窗口过滤，不触碰存储类型与归档。
func ListRecords(c *gin.Context) {
	if !transferEnabled(c) {
		return
	}
	device, ok := deviceFromRequest(c)
	if !ok {
		return
	}
	box := strings.TrimSpace(strings.ToLower(c.Query("box")))
	if box != "in" && box != "out" {
		box = "all"
	}
	since := time.Now().Add(-time.Duration(model.Configs.Transfer.EffectiveRetentionDays()) * 24 * time.Hour)
	items, err := db.ListTransferItemsForDevice(device.Namespace, device.ID, box, since)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error", "读取发送记录失败")
		return
	}
	ids := make([]uint, 0, len(items)*2)
	seen := map[uint]bool{}
	for _, it := range items {
		if !seen[it.SenderDeviceID] {
			seen[it.SenderDeviceID] = true
			ids = append(ids, it.SenderDeviceID)
		}
		if !seen[it.ReceiverDeviceID] {
			seen[it.ReceiverDeviceID] = true
			ids = append(ids, it.ReceiverDeviceID)
		}
	}
	devices, err := db.ListTransferDevicesByIDs(ids)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error", "读取设备信息失败")
		return
	}
	byID := make(map[uint]*dbTable.TransferDevice, len(devices))
	for i := range devices {
		byID[devices[i].ID] = &devices[i]
	}
	records := make([]gin.H, 0, len(items))
	for i := range items {
		it := &items[i]
		direction := "out"
		if it.ReceiverDeviceID == device.ID {
			direction = "in"
		}
		sender := deviceRef{}
		if d, ok := byID[it.SenderDeviceID]; ok {
			sender = refOf(d)
		}
		receiver := deviceRef{}
		if d, ok := byID[it.ReceiverDeviceID]; ok {
			receiver = refOf(d)
		}
		records = append(records, gin.H{
			"id":           it.ID,
			"sessionId":    it.SessionID,
			"direction":    direction,
			"sender":       sender,
			"receiver":     receiver,
			"name":         it.FileName,
			"size":         it.Size,
			"mime":         it.MimeType,
			"uploaded":     it.Uploaded,
			"downloaded":   it.Downloaded,
			"createdAt":    it.CreatedAt,
			"downloadedAt": it.DownloadedAt,
		})
	}
	c.JSON(http.StatusOK, gin.H{"records": records})
}

// ServeH5 返回内嵌的手机/浏览器上传页。票据在 URL fragment 中，不进入服务端访问日志。
func ServeH5(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/html; charset=utf-8", indexHTML)
}

// RegisterRoutes 注册 H5 页面与 API。API 放在 /api/transfer 下：/transfer/... 三段路径
// 会与课表路由 /:school/:grade/:class 重叠（学校名可以叫 transfer），/api 前缀已被天气接口占用，不会新增冲突。
func RegisterRoutes(router *gin.Engine) {
	router.GET("/transfer", ServeH5)
	router.GET("/transfer/", ServeH5)
	g := router.Group("/api/transfer")
	g.POST("/device/register", RegisterDevice)
	g.GET("/device/me", GetDevice)
	g.POST("/session", CreateSession)
	g.POST("/session/join", JoinSession)
	g.GET("/session/:id", GetSession)
	g.DELETE("/session/:id", EndSession)
	g.POST("/items", SendItems)
	g.POST("/items/:id/confirm", ConfirmItem)
	g.POST("/items/:id/download-url", DownloadURL)
	g.POST("/items/:id/ack", AckItem)
	g.GET("/records", ListRecords)
}
