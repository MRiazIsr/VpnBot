package dispatcher

import (
	"crypto/rand"
	"errors"
	"time"

	"gorm.io/gorm"

	"vpnbot/database"
	"vpnbot/service/probe"
)

const (
	CodeTTLBot    = 7 * 24 * time.Hour // код из бота и из файла
	CodeTTLDevice = 15 * time.Minute   // код «для другого устройства»

	// seenEvery — как часто Auth обновляет «был на связи»: запрос приложения не
	// должен каждый раз писать в базу.
	seenEvery = time.Hour

	maxModelLen      = 64
	maxAppVersionLen = 24
)

var (
	ErrBadCode  = errors.New("bad code")  // неверный, истёкший, использованный
	ErrNoDevice = errors.New("no device") // ключ или отпечаток неизвестен либо отозван
)

// Meta — что приложение сообщает об устройстве при входе.
type Meta struct{ Model, AppVersion string }

// IssueCode выдаёт пользователю одноразовый код входа со сроком ttl и заодно
// убирает его использованные и истёкшие коды.
func IssueCode(db *gorm.DB, secret []byte, userID uint, ttl time.Duration, now time.Time) (string, error) {
	// UTC здесь и ниже: SQLite сравнивает времена как строки.
	if err := db.Where("user_id = ? AND (used_at IS NOT NULL OR expires_at <= ?)", userID, now.UTC()).
		Delete(&database.AppLoginCode{}).Error; err != nil {
		return "", err
	}
	code, err := NewCode(rand.Reader)
	if err != nil {
		return "", err
	}
	row := database.AppLoginCode{
		CodeHash: Hash(secret, "code", code), UserID: userID,
		ExpiresAt: now.Add(ttl).UTC(), CreatedAt: now.UTC(),
	}
	if err := db.Create(&row).Error; err != nil {
		return "", err
	}
	return code, nil
}

// Login меняет код на ключ устройства. Код гасится в одной транзакции с записью
// устройства: вход не удался — код остался цел, удался — второй раз не сработает.
func Login(db *gorm.DB, secret []byte, code, deviceID string, m Meta, now time.Time) (string, error) {
	if !ValidDeviceID(deviceID) {
		return "", ErrNoDevice
	}
	code, ok := NormalizeCode(code)
	if !ok {
		return "", ErrBadCode
	}
	key, err := NewDeviceKey(rand.Reader)
	if err != nil {
		return "", err
	}
	codeHash := Hash(secret, "code", code)

	err = db.Transaction(func(tx *gorm.DB) error {
		// Первым идёт запрос на запись: SQLite сразу берёт блокировку записи и ждёт
		// её, а транзакция, начатая с чтения, на записи получает отказ без ожидания.
		// Один UPDATE с условием и есть «код одноразовый»: из двух одновременных
		// входов строку изменит один.
		burn := tx.Model(&database.AppLoginCode{}).
			Where("code_hash = ? AND used_at IS NULL AND expires_at > ?", codeHash, now.UTC()).
			Update("used_at", now.UTC())
		if burn.Error != nil {
			return burn.Error
		}
		if burn.RowsAffected != 1 {
			return ErrBadCode
		}
		var lc database.AppLoginCode
		if err := tx.Where("code_hash = ?", codeHash).Take(&lc).Error; err != nil {
			return err
		}

		// Устройство перешло в другую учётную запись: в прежней его больше нет.
		if err := tx.Model(&database.AppDevice{}).
			Where("fingerprint = ? AND user_id <> ? AND revoked_at IS NULL", deviceID, lc.UserID).
			Update("revoked_at", now.UTC()).Error; err != nil {
			return err
		}

		var dev database.AppDevice
		if err := tx.Where("fingerprint = ? AND user_id = ? AND revoked_at IS NULL", deviceID, lc.UserID).
			Order("id DESC").Limit(1).Find(&dev).Error; err != nil {
			return err
		}
		if dev.ID == 0 {
			dev = database.AppDevice{UserID: lc.UserID, Fingerprint: deviceID, CreatedAt: now.UTC()}
		}
		dev.KeyHash = Hash(secret, "key", key)
		dev.Model, dev.AppVersion = probe.Clean(m.Model, maxModelLen), probe.Clean(m.AppVersion, maxAppVersionLen)
		dev.LastSeenAt = now.UTC()
		return tx.Save(&dev).Error
	})
	if err != nil {
		return "", err
	}
	return key, nil
}

// Restore возвращает переустановленное приложение в его учётную запись: тот же
// отпечаток получает новый ключ взамен старого.
func Restore(db *gorm.DB, secret []byte, deviceID string, m Meta, now time.Time) (string, error) {
	if !ValidDeviceID(deviceID) {
		return "", ErrNoDevice
	}
	key, err := NewDeviceKey(rand.Reader)
	if err != nil {
		return "", err
	}
	var dev database.AppDevice
	if err := db.Where("fingerprint = ? AND revoked_at IS NULL", deviceID).
		Order("id DESC").Limit(1).Find(&dev).Error; err != nil {
		return "", err
	}
	if dev.ID == 0 {
		return "", ErrNoDevice
	}
	// Условие повторено: между чтением и записью устройство могли отозвать.
	upd := db.Model(&database.AppDevice{}).Where("id = ? AND revoked_at IS NULL", dev.ID).
		Updates(map[string]any{
			"key_hash":     Hash(secret, "key", key),
			"model":        probe.Clean(m.Model, maxModelLen),
			"app_version":  probe.Clean(m.AppVersion, maxAppVersionLen),
			"last_seen_at": now.UTC(),
		})
	if upd.Error != nil {
		return "", upd.Error
	}
	if upd.RowsAffected != 1 {
		return "", ErrNoDevice
	}
	return key, nil
}

// Auth находит не отозванное устройство по ключу и его пользователя. Статус
// пользователя не проверяет: это дело обработчика. Ошибка базы — не ErrNoDevice:
// по ErrNoDevice приложение считает, что из него вышли.
func Auth(db *gorm.DB, secret []byte, key string, now time.Time) (database.AppDevice, database.User, error) {
	var dev database.AppDevice
	var user database.User
	if key == "" {
		return dev, user, ErrNoDevice
	}
	if err := db.Where("key_hash = ? AND revoked_at IS NULL", Hash(secret, "key", key)).
		Limit(1).Find(&dev).Error; err != nil {
		return dev, user, err
	}
	if dev.ID == 0 {
		return dev, user, ErrNoDevice
	}
	if err := db.Where("id = ?", dev.UserID).Limit(1).Find(&user).Error; err != nil {
		return dev, user, err
	}
	if user.ID == 0 {
		return dev, user, ErrNoDevice
	}
	if now.Sub(dev.LastSeenAt) >= seenEvery {
		dev.LastSeenAt = now.UTC()
		db.Model(&database.AppDevice{}).Where("id = ?", dev.ID).Update("last_seen_at", dev.LastSeenAt)
	}
	return dev, user, nil
}

// Logout отзывает ключ устройства.
func Logout(db *gorm.DB, deviceID uint, now time.Time) error {
	return db.Model(&database.AppDevice{}).Where("id = ? AND revoked_at IS NULL", deviceID).
		Update("revoked_at", now.UTC()).Error
}

// Devices — сколько у пользователя не отозванных устройств.
func Devices(db *gorm.DB, userID uint) int64 {
	var n int64
	db.Model(&database.AppDevice{}).Where("user_id = ? AND revoked_at IS NULL", userID).Count(&n)
	return n
}
