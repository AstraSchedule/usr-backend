package dbTable

import "time"

// TransferDevice 一次设备注册。短码用于界面选择，TokenHash 才是访问凭证。
// Namespace 在 main 分支恒为 "default"，在 saas/main 分支由租户中间件写入。
type TransferDevice struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	Namespace  string    `gorm:"size:128;not null;uniqueIndex:idx_transfer_device_code,priority:1" json:"namespace"`
	DeviceCode string    `gorm:"size:16;not null;uniqueIndex:idx_transfer_device_code,priority:2" json:"code"`
	TokenHash  string    `gorm:"size:64;not null;uniqueIndex" json:"-"`
	Name       string    `gorm:"size:64" json:"name"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

// TransferSession 短期配对会话：电脑创建，手机凭票据或配对码加入。
type TransferSession struct {
	ID           uint       `gorm:"primaryKey" json:"id"`
	Namespace    string     `gorm:"size:128;not null;uniqueIndex:idx_transfer_session_ticket,priority:1;uniqueIndex:idx_transfer_session_code,priority:1" json:"namespace"`
	HostDeviceID uint       `gorm:"not null;index" json:"host_device_id"`
	TicketHash   string     `gorm:"size:64;not null;uniqueIndex:idx_transfer_session_ticket,priority:2" json:"-"`
	CodeHash     string     `gorm:"size:64;not null;uniqueIndex:idx_transfer_session_code,priority:2" json:"-"`
	ExpiresAt    time.Time  `gorm:"not null;index" json:"expires_at"`
	EndedAt      *time.Time `json:"ended_at"`
	CreatedAt    time.Time  `json:"created_at"`
}

// TransferSessionParticipant 会话参与者；电脑作为 host 也写入一条。
type TransferSessionParticipant struct {
	SessionID  uint      `gorm:"primaryKey" json:"session_id"`
	DeviceID   uint      `gorm:"primaryKey;index" json:"device_id"`
	JoinedAt   time.Time `json:"joined_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

// TransferItem 一条显式发送记录（每个文件一条），只允许发送方与接收方访问。
type TransferItem struct {
	ID               uint       `gorm:"primaryKey" json:"id"`
	Namespace        string     `gorm:"size:128;not null;index" json:"namespace"`
	SessionID        uint       `gorm:"not null;index" json:"session_id"`
	SenderDeviceID   uint       `gorm:"not null;index" json:"sender_device_id"`
	ReceiverDeviceID uint       `gorm:"not null;index" json:"receiver_device_id"`
	ObjectKey        string     `gorm:"size:512;not null;uniqueIndex" json:"object_key"`
	FileName         string     `gorm:"size:255;not null" json:"name"`
	Size             int64      `gorm:"not null" json:"size"`
	MimeType         string     `gorm:"size:128" json:"mime"`
	ETag             string     `gorm:"column:etag;size:128" json:"-"`
	Uploaded         bool       `gorm:"not null;default:false" json:"uploaded"`
	Downloaded       bool       `gorm:"not null;default:false" json:"downloaded"`
	CreatedAt        time.Time  `gorm:"index" json:"created_at"`
	UploadedAt       *time.Time `json:"uploaded_at"`
	DownloadedAt     *time.Time `json:"downloaded_at"`
}
