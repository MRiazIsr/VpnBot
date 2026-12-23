package bot

import (
	"errors"
	"vpnbot/database"
)

// activeUser — пользователь с действующим доступом. Единственная проверка
// доступа в боте: кнопки живут и в старых сообщениях, поэтому её проходит каждый
// обработчик, который что-то выдаёт. Текст ошибки показывается человеку.
func activeUser(tgID int64) (database.User, error) {
	var user database.User
	if err := database.DB.Where("telegram_id = ?", tgID).First(&user).Error; err != nil {
		return user, errors.New("❌ Пользователь не найден. Отправьте /start.")
	}
	switch user.Status {
	case "active":
		return user, nil
	case "expired":
		return user, errors.New("⏸ Лимит трафика исчерпан, доступ приостановлен. Напишите администратору.")
	}
	return user, errors.New("⛔ Ваш доступ заблокирован.")
}

// saveApproved записывает одобренного пользователя. Удалённый из панели остаётся
// в базе (мягкое удаление) и держит уникальное имя user_<id> — такую запись
// поднимаем с новыми ключами и обнулённым трафиком, история по дням сохраняется.
func saveApproved(u *database.User) error {
	var old database.User
	err := database.DB.Unscoped().Where("username = ? AND deleted_at IS NOT NULL", u.Username).First(&old).Error
	if err != nil {
		return database.DB.Create(u).Error
	}
	u.ID, u.CreatedAt = old.ID, old.CreatedAt
	return database.DB.Unscoped().Save(u).Error
}
