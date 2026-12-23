package service

import "vpnbot/database"

// SetUserLimit меняет лимит трафика (0 — безлимит). Исчерпавшему лимит он же
// возвращает доступ, если запас появился: тогда revived, и вызывающий применяет
// настройки. Счётчик трафика не трогает: его в это же время пишет учёт.
func SetUserLimit(user *database.User, limit int64) (revived bool, err error) {
	user.TrafficLimit = limit
	changes := map[string]any{"traffic_limit": limit}
	if user.Status == "expired" && (limit == 0 || user.TrafficUsed < limit) {
		user.Status, revived = "active", true
		changes["status"] = user.Status
	}
	return revived, database.DB.Model(&database.User{}).Where("id = ?", user.ID).Updates(changes).Error
}
