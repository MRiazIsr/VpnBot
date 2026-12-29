package dispatcher

import (
	"vpnbot/database"

	"gorm.io/gorm"
)

// LatestRelease — файл приложения, который раздаёт бот: последний присланный
// админом (bot/appfile.go). false — файла ещё нет.
func LatestRelease(db *gorm.DB) (database.AppRelease, bool) {
	var rel database.AppRelease
	err := db.Order("id DESC").First(&rel).Error
	return rel, err == nil
}
