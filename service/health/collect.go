package health

import (
	"fmt"

	"vpnbot/service"
)

// Collect builds one cycle of signals.
//   - Per enabled inbound: chain reachability via service.CheckAllInboundPorts().
//     Both legs down -> Bad. Exactly one leg down -> Partial (early warning).
func Collect() []SignalResult {
	var out []SignalResult

	for _, pc := range service.CheckAllInboundPorts() {
		out = append(out, signalFor(pc))
	}

	return out
}

// Сигнал telemt удалён намеренно. Он считал долю "handshake timeout" в журнале
// telemt и поднимал тревогу с 40%, но эту долю набивают старые ссылки, бьющие
// напрямую в Hetzner:9443 в обход туннеля. Замер 23.08.2026 на боевом хосте:
// 3 таймаута против 5 установленных за час, то есть 37% — вплотную к порогу.
// Сигнал перескакивал границу туда-обратно, и каждый переход слал сообщение
// админу. Метрика, живущая на пороге, вреднее отсутствия метрики.
//
// Здоровье MTProto надо мерить доставкой через плечо, а не текстом в журнале;
// пока такой пробы нет, сигнала нет.

// signalFor — сигнал по одному входу. Вход, который есть только на RuVDS
// (маска, вход на Xray), с Hetzner не сверяется: там его порта нет.
func signalFor(pc service.PortCheck) SignalResult {
	res := SignalResult{
		Service: fmt.Sprintf("inbound:%d", pc.Port),
		Label:   fmt.Sprintf("%s :%d (%s)", pc.Protocol, pc.Port, pc.Tag),
	}
	if pc.RuVDSOnly {
		if !pc.RuVDSReachable {
			res.Bad = true
			res.Reason = "порт недоступен (RuVDS)"
		}
		return res
	}
	bothDown := !pc.RuVDSReachable && !pc.HetznerReachable
	oneDown := pc.RuVDSReachable != pc.HetznerReachable
	if bothDown {
		res.Reason = "порт недоступен (RuVDS и Hetzner)"
	} else if oneDown {
		if !pc.RuVDSReachable {
			res.Reason = "RuVDS-цепочка недоступна, Hetzner ок"
		} else {
			res.Reason = "Hetzner недоступен, RuVDS ок"
		}
	}
	res.Bad, res.Partial = bothDown, oneDown
	return res
}
