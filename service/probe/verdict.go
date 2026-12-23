package probe

import "vpnbot/database"

// Выводы по прогону. Это тексты для владельца: они идут в сообщение бота как есть.
const (
	VerdictTunnel     = "туннель работает"
	VerdictTunnelDown = "туннель не пропускает данные"
	VerdictOpen       = "открыто"
	VerdictWhitePass  = "белый список, наш адрес проходит"
	VerdictWhitelist  = "белый список"
	VerdictFreeze     = "заморозка"
	VerdictBlocked    = "адрес закрыт"
	VerdictOffline    = "нет сети"
)

// RunVerdict сводит строки одного прогона в один вывод.
//
// «Свои данные» — выкачка не меньше MinBytes через наш адрес, порт профиля или
// путь приложения.
// Стук в порт (knock) данными не считается: под белым списком соединение
// устанавливается и без них.
func RunVerdict(rows []database.ProbeResult) string {
	var ru, world, own, partial bool
	other := 0 // строки не про туннель
	for _, r := range rows {
		if r.Kind != KindTunnel {
			other++
		}
		switch {
		case r.Kind == KindTunnel && r.OK:
			return VerdictTunnel
		case r.Kind == KindRU && r.OK:
			ru = true
		case r.Kind == KindWorld && r.OK:
			world = true
		case (r.Kind == KindEntry || r.Kind == KindPort || r.Kind == KindPath) && r.Mode == ModeBytes:
			if r.OK {
				own = true
			} else if r.Bytes > 0 {
				partial = true
			}
		}
	}
	switch {
	case len(rows) > 0 && other == 0:
		// Человек сказал, что VPN включён: мерился только туннель, и он не ответил.
		// shortcut: профиль с выходом в России сюда попадает всегда — адрес туннеля
		// из России закрыт; когда появится цель, видимая только через такой выход, проверять её.
		return VerdictTunnelDown
	case !ru && !world && !own:
		return VerdictOffline
	case own && ru && !world:
		return VerdictWhitePass
	case own:
		return VerdictOpen
	case ru && !world:
		return VerdictWhitelist
	case partial:
		// Данные пошли и оборвались: так ведёт себя заморозка, а не бан адреса.
		return VerdictFreeze
	}
	return VerdictBlocked
}
