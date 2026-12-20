package db

import (
	"time"

	"AstraScheduleServerGo/model/dbTable"

	"gorm.io/gorm/clause"
)

func CreateTransferDevice(device *dbTable.TransferDevice) error {
	return GetDB().Create(device).Error
}

func FindTransferDeviceByTokenHash(hash string) (*dbTable.TransferDevice, error) {
	var device dbTable.TransferDevice
	err := GetDB().Where("token_hash = ?", hash).Take(&device).Error
	if err != nil {
		return nil, err
	}
	return &device, nil
}

func FindTransferDeviceByCode(namespace, code string) (*dbTable.TransferDevice, error) {
	var device dbTable.TransferDevice
	err := GetDB().Where("namespace = ? AND device_code = ?", namespace, code).Take(&device).Error
	if err != nil {
		return nil, err
	}
	return &device, nil
}

func FindTransferDeviceByID(id uint) (*dbTable.TransferDevice, error) {
	var device dbTable.TransferDevice
	err := GetDB().Where(whereID, id).Take(&device).Error
	if err != nil {
		return nil, err
	}
	return &device, nil
}

func TouchTransferDevice(id uint, now time.Time) error {
	return GetDB().Model(&dbTable.TransferDevice{}).Where(whereID, id).Update("last_seen_at", now).Error
}

func CreateTransferSession(session *dbTable.TransferSession) error {
	return GetDB().Create(session).Error
}

func FindTransferSessionByID(namespace string, id uint) (*dbTable.TransferSession, error) {
	var session dbTable.TransferSession
	err := GetDB().Where("id = ? AND namespace = ?", id, namespace).Take(&session).Error
	if err != nil {
		return nil, err
	}
	return &session, nil
}

func FindTransferSessionByTicketHash(namespace, hash string) (*dbTable.TransferSession, error) {
	var session dbTable.TransferSession
	err := GetDB().Where("namespace = ? AND ticket_hash = ?", namespace, hash).Take(&session).Error
	if err != nil {
		return nil, err
	}
	return &session, nil
}

func FindTransferSessionByCodeHash(namespace, hash string) (*dbTable.TransferSession, error) {
	var session dbTable.TransferSession
	err := GetDB().Where("namespace = ? AND code_hash = ?", namespace, hash).Take(&session).Error
	if err != nil {
		return nil, err
	}
	return &session, nil
}

func EndTransferSession(namespace string, id uint, now time.Time) error {
	return GetDB().Model(&dbTable.TransferSession{}).
		Where("id = ? AND namespace = ? AND ended_at IS NULL", id, namespace).
		Update("ended_at", now).Error
}

func AddTransferParticipant(sessionID, deviceID uint, now time.Time) error {
	p := &dbTable.TransferSessionParticipant{
		SessionID:  sessionID,
		DeviceID:   deviceID,
		JoinedAt:   now,
		LastSeenAt: now,
	}
	return GetDB().Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "session_id"}, {Name: "device_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"last_seen_at"}),
	}).Create(p).Error
}

func RemoveTransferParticipant(sessionID, deviceID uint) error {
	return GetDB().Where("session_id = ? AND device_id = ?", sessionID, deviceID).
		Delete(&dbTable.TransferSessionParticipant{}).Error
}

func TouchTransferParticipant(sessionID, deviceID uint, now time.Time) error {
	return GetDB().Model(&dbTable.TransferSessionParticipant{}).
		Where("session_id = ? AND device_id = ?", sessionID, deviceID).
		Update("last_seen_at", now).Error
}

func IsTransferParticipant(sessionID, deviceID uint) (bool, error) {
	var count int64
	err := GetDB().Model(&dbTable.TransferSessionParticipant{}).
		Where("session_id = ? AND device_id = ?", sessionID, deviceID).Count(&count).Error
	return count > 0, err
}

func ListTransferParticipants(sessionID uint) ([]dbTable.TransferDevice, error) {
	devices := make([]dbTable.TransferDevice, 0)
	err := GetDB().Table("transfer_devices").
		Select("transfer_devices.*").
		Joins("JOIN transfer_session_participants ON transfer_session_participants.device_id = transfer_devices.id").
		Where("transfer_session_participants.session_id = ?", sessionID).
		Order("transfer_session_participants.joined_at ASC").
		Find(&devices).Error
	return devices, err
}

func CreateTransferItems(items []dbTable.TransferItem) error {
	return GetDB().Create(&items).Error
}

func FindTransferItem(namespace string, id uint) (*dbTable.TransferItem, error) {
	var item dbTable.TransferItem
	err := GetDB().Where("id = ? AND namespace = ?", id, namespace).Take(&item).Error
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// MarkTransferItemUploaded 只在 uploaded=false 时写入，返回是否由本次调用完成确认。
// 并发确认时只有第一个能写入 ETag，后到者不会覆盖。
func MarkTransferItemUploaded(namespace string, id uint, etag string, now time.Time) (bool, error) {
	res := GetDB().Model(&dbTable.TransferItem{}).
		Where("id = ? AND namespace = ? AND uploaded = ?", id, namespace, false).
		Updates(map[string]any{"uploaded": true, "uploaded_at": now, "etag": etag})
	return res.RowsAffected > 0, res.Error
}

func MarkTransferItemDownloaded(namespace string, id uint, now time.Time) error {
	return GetDB().Model(&dbTable.TransferItem{}).
		Where("id = ? AND namespace = ?", id, namespace).
		Updates(map[string]any{"downloaded": true, "downloaded_at": now}).Error
}

func ListTransferItemsForDevice(namespace string, deviceID uint, box string, since time.Time) ([]dbTable.TransferItem, error) {
	items := make([]dbTable.TransferItem, 0)
	q := GetDB().Where("namespace = ? AND uploaded = ? AND created_at >= ?", namespace, true, since)
	switch box {
	case "in":
		q = q.Where("receiver_device_id = ?", deviceID)
	case "out":
		q = q.Where("sender_device_id = ?", deviceID)
	default:
		q = q.Where("(sender_device_id = ? OR receiver_device_id = ?)", deviceID, deviceID)
	}
	err := q.Order("created_at DESC, id DESC").Find(&items).Error
	return items, err
}

// CleanupExpiredTransfer 懒清理：删除过期/结束超过 24 小时的会话及参与者、
// 超过 24 小时仍未确认上传的发送记录（覆盖慢速大文件上传），以及超过保留期的已确认记录。
// 对象存储里的文件由 bucket 生命周期规则处理，这里只清数据库。
func CleanupExpiredTransfer(now time.Time, retention time.Duration) error {
	dbConn := GetDB()
	sessionCutoff := now.Add(-24 * time.Hour)
	// 用子查询删除参与者，避免积压大量过期会话时 IN 占位符超过数据库上限
	expired := dbConn.Model(&dbTable.TransferSession{}).Select("id").
		Where("expires_at < ? OR (ended_at IS NOT NULL AND ended_at < ?)", sessionCutoff, sessionCutoff)
	if err := dbConn.Where("session_id IN (?)", expired).Delete(&dbTable.TransferSessionParticipant{}).Error; err != nil {
		return err
	}
	if err := dbConn.Where("expires_at < ? OR (ended_at IS NOT NULL AND ended_at < ?)", sessionCutoff, sessionCutoff).
		Delete(&dbTable.TransferSession{}).Error; err != nil {
		return err
	}
	if err := dbConn.Where("uploaded = ? AND created_at < ?", false, now.Add(-24*time.Hour)).
		Delete(&dbTable.TransferItem{}).Error; err != nil {
		return err
	}
	return dbConn.Where("uploaded = ? AND created_at < ?", true, now.Add(-retention)).
		Delete(&dbTable.TransferItem{}).Error
}

func ListTransferDevicesByIDs(ids []uint) ([]dbTable.TransferDevice, error) {
	devices := make([]dbTable.TransferDevice, 0)
	if len(ids) == 0 {
		return devices, nil
	}
	err := GetDB().Where("id IN ?", ids).Find(&devices).Error
	return devices, err
}
