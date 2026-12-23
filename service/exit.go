package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"sync"
	"vpnbot/database"

	"github.com/v2fly/v2ray-core/v4/app/stats/command"
)

// Удалённые выходы: серверы, которые выпускают трафик людей в интернет так же,
// как локальный sing-box, и получают его конфиг по SSH. Relay на RuVDS выбирает
// между ними тем же selector'ом, что и между плечами (docs/second-exit.md).

// RemoteExit — один удалённый выход. Name — метка сервера в учёте трафика.
type RemoteExit struct {
	Name   string
	target sshTarget
}

// remoteExits читает EXIT2_IP, EXIT3_IP… до первой пустой переменной.
// Выход №1 — локальный sing-box, у него блока переменных нет.
func remoteExits() []RemoteExit {
	var out []RemoteExit
	for i := 2; ; i++ {
		t := sshTargetFromEnv(fmt.Sprintf("EXIT%d_", i))
		if t.ip == "" {
			return out
		}
		out = append(out, RemoteExit{Name: fmt.Sprintf("exit%d", i), target: t})
	}
}

// buildExitConfig — конфиг sing-box удалённого выхода: копия локального, чтобы
// любой профиль работал через любой выход. Отличие одно — журнал соединений
// (кто и куда ходил) на чужой площадке не ведём.
func buildExitConfig(inbounds []database.InboundConfig, users []database.User) SingBoxConfig {
	cfg := buildSingBoxConfig(inbounds, users, nil, "")
	cfg.Log.Level = "warn"
	return cfg
}

// pushExitConfig кладёт конфиг на выход и ставит стража DHT: жалобы на
// торренты приходят хостеру любого выхода.
func pushExitConfig(ex RemoteExit, cfg []byte) error {
	client, err := sshDial(ex.target)
	if err != nil {
		return fmt.Errorf("SSH: %w", err)
	}
	defer client.Close()
	if err := deploySingboxConfig(client, cfg); err != nil {
		return err
	}
	if out, err := runSSH(client, torrentGuardScript()); err != nil {
		return fmt.Errorf("torrent guard: %w: %s", err, out)
	}
	return nil
}

// exitSyncer помнит выходы, до которых не дошёл последний конфиг. Такой выход
// живёт со старым списком людей, пока не получит новый.
type exitSyncer struct {
	push func(ex RemoteExit, cfg []byte) error

	mu    sync.Mutex
	stale map[string]bool
}

var exitSync = &exitSyncer{push: pushExitConfig}

func (s *exitSyncer) deliver(ex RemoteExit, cfg []byte) error {
	err := s.push(ex, cfg)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stale == nil {
		s.stale = map[string]bool{}
	}
	s.stale[ex.Name] = err != nil
	return err
}

func (s *exitSyncer) isStale(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stale[name]
}

// retryStale повторяет доставку отставшим выходам. Исправные не трогает:
// доставка перечитывает sing-box и рвёт соединения людей.
func (s *exitSyncer) retryStale(exits []RemoteExit, build func() ([]byte, error)) {
	var cfg []byte
	for _, ex := range exits {
		if !s.isStale(ex.Name) {
			continue
		}
		if cfg == nil {
			var err error
			if cfg, err = build(); err != nil {
				log.Println("exit config:", err)
				return
			}
		}
		if err := s.deliver(ex, cfg); err != nil {
			log.Printf("exit redeploy %s: %v", ex.Name, err)
		}
	}
}

func marshalExitConfig(inbounds []database.InboundConfig, users []database.User) ([]byte, error) {
	return json.MarshalIndent(buildExitConfig(inbounds, users), "", "  ")
}

// deployExits раздаёт конфиг всем удалённым выходам. Ошибка одного выхода не
// мешает остальным.
//
// shortcut: выходы обходятся по очереди, недоступный добавляет к каждой
// пересборке свои 10 с ожидания SSH; при трёх и более выходах — параллельно.
func deployExits(inbounds []database.InboundConfig, users []database.User) error {
	exits := remoteExits()
	if len(exits) == 0 {
		return nil
	}
	cfg, err := marshalExitConfig(inbounds, users)
	if err != nil {
		return err
	}
	var errs []error
	for _, ex := range exits {
		if err := exitSync.deliver(ex, cfg); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", ex.Name, err))
		}
	}
	return errors.Join(errs...)
}

var exitPollers sync.Map // имя выхода → *statsPoller

// newExitPoller — опросчик счётчиков выхода. primed сразу: счётчики выхода
// читает только vpnbot и всегда со сбросом, поэтому всё в них ещё не учтено,
// в том числе трафик за время, пока vpnbot не работал.
func newExitPoller(name string, query statsQuerier) *statsPoller {
	return &statsPoller{server: name, query: query, primed: true}
}

// exitPoller возвращает один и тот же опросчик выхода на всё время работы процесса.
func exitPoller(ex RemoteExit) *statsPoller {
	if p, ok := exitPollers.Load(ex.Name); ok {
		return p.(*statsPoller)
	}
	p, _ := exitPollers.LoadOrStore(ex.Name, newExitPoller(ex.Name, func(ctx context.Context, reset bool) ([]*command.Stat, error) {
		client, err := sshDial(ex.target)
		if err != nil {
			return nil, fmt.Errorf("SSH: %w", err)
		}
		dial := func(ctx context.Context, addr string) (net.Conn, error) { return client.Dial("tcp", addr) }
		return grpcStatsQuerier(ApiAddr, dial, func() { client.Close() })(ctx, reset)
	}))
	return p.(*statsPoller)
}

// pollExits — один круг по выходам: отставшим повторно отдать конфиг, со всех
// снять счётчики трафика.
func pollExits() {
	exits := remoteExits()
	exitSync.retryStale(exits, func() ([]byte, error) {
		var users []database.User
		database.DB.Where("status = ?", "active").Find(&users)
		var inbounds []database.InboundConfig
		database.DB.Where("enabled = ?", true).Order("sort_order").Find(&inbounds)
		return marshalExitConfig(inbounds, users)
	})
	telemtExitSync.retryStale(exits, exitTelemtBundleFromDB)
	for _, ex := range exits {
		if err := exitPoller(ex).poll(); err != nil {
			log.Printf("traffic %s: %v", ex.Name, err)
		}
	}
}
