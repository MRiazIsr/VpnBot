package service

// localDestBlockRules закрывает клиентам VPN адреса самого сервера: loopback,
// частные и служебные сети. Иначе через прокси достаются API vpnbot, панель
// управления Caddy (без пароля) и контейнеры соседних проектов.
//
// resolve обязателен: без него запрет по ip_cidr обходится именем (localhost,
// любой домен с A-записью 127.0.0.1). Публичные адреса сервера не закрыты
// намеренно — через них клиент обновляет подписку, не отключая VPN.
func localDestBlockRules() []RouteRule {
	return []RouteRule{
		{Action: "resolve"},
		{
			IPCIDR: []string{
				"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
				"169.254.0.0/16", "100.64.0.0/10", "0.0.0.0/8", "224.0.0.0/4", "240.0.0.0/4",
				"::1/128", "::/128", "fc00::/7", "fe80::/10", "ff00::/8",
			},
			Action: "reject",
		},
	}
}

// routeRules — порядок правил, общий для Hetzner и RuVDS: торренты, запрет
// локальных адресов, и только потом правила инбаундов. Правило инбаунда
// (ExitOutbound) завершает разбор, поэтому запреты стоят раньше него.
func routeRules(perInbound []RouteRule) []RouteRule {
	rules := append(torrentBlockRules(), localDestBlockRules()...)
	return append(rules, perInbound...)
}
