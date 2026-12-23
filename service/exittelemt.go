package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"vpnbot/database"
)

// Доставка конфигов telemt на удалённые выходы: MTProto идёт через relay по
// тем же плечам, что VPN, и на каждом выходе его ждёт такой же telemt
// (docs/second-exit.md, раздел «MTProto»).

// telemtDeliverScript — скрипт для выхода: положить конфиг и перезапустить
// telemt, только если конфиг изменился. Лишний перезапуск рвёт сессии людей,
// а vpnbot отдаёт конфиг при каждом своём старте.
//
// Файл-метка .ok ставится после удачного перезапуска. Без неё повтор доставки
// увидел бы на диске уже новый конфиг и не перезапустил бы telemt, который
// работает со старым списком людей. Выход без пользователя telemt MTProto не
// обслуживает: секреты туда не пишутся, доставка завершается ошибкой.
func telemtDeliverScript(path, unit string, toml []byte) string {
	next := path + ".new"
	return fmt.Sprintf(`set -e
id -u telemt >/dev/null
%[1]s
chgrp telemt '%[2]s'
chmod 640 '%[2]s'
if cmp -s '%[2]s' '%[3]s' && [ -e '%[3]s.ok' ]; then
  rm -f '%[2]s'
else
  rm -f '%[3]s.ok'
  mv -f '%[2]s' '%[3]s'
  systemctl restart %[4]s
  : > '%[3]s.ok'
fi`, secretFileCmd(next, toml), next, path, unit)
}

// pushExitTelemt кладёт на выход конфиги обоих telemt из набора.
func pushExitTelemt(ex RemoteExit, bundle []byte) error {
	var b telemtBundle
	if err := json.Unmarshal(bundle, &b); err != nil {
		return fmt.Errorf("набор конфигов telemt: %w", err)
	}
	client, err := sshDial(ex.target)
	if err != nil {
		return fmt.Errorf("SSH: %w", err)
	}
	defer client.Close()
	if out, err := runSSH(client, telemtDeliverScript(TelemetConfigPath, "telemt", b.Main)); err != nil {
		return fmt.Errorf("telemt: %w: %s", err, out)
	}
	if b.Alt != nil {
		if out, err := runSSH(client, telemtDeliverScript(TelemetAltConfigPath, TelemetAltService, b.Alt)); err != nil {
			return fmt.Errorf("%s: %w: %s", TelemetAltService, err, out)
		}
	}
	return nil
}

var telemtExitSync = &exitSyncer{push: pushExitTelemt}

// deployExitsTelemt раздаёт конфиги telemt всем удалённым выходам. Ошибка
// одного выхода не мешает остальным; отставший получит конфиг из pollExits.
//
// shortcut: выходы обходятся по очереди и в том же вызове, что добавляет
// пользователя; недоступный выход задерживает его на 10 с ожидания SSH. При
// трёх и более выходах — параллельно, как и deployExits.
func deployExitsTelemt(cfg database.TelemetConfig) error {
	exits := remoteExits()
	if len(exits) == 0 {
		return nil
	}
	bundle, err := buildExitTelemtBundle(cfg)
	if err != nil {
		return err
	}
	var errs []error
	for _, ex := range exits {
		if err := telemtExitSync.deliver(ex, bundle); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", ex.Name, err))
		}
	}
	return errors.Join(errs...)
}

// exitTelemtBundleFromDB — набор для повторной доставки отставшему выходу.
func exitTelemtBundleFromDB() ([]byte, error) {
	var cfg database.TelemetConfig
	if err := database.DB.First(&cfg).Error; err != nil {
		return nil, err
	}
	return buildExitTelemtBundle(cfg)
}
