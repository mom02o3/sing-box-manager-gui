package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/xiaobei/singbox-manager/internal/fileutil"
)

type proxySetting struct {
	Scope   string
	Key     string
	Value   string
	Missing bool
}

type desktopProxyBackend interface {
	name() string
	plan(context.Context, string) ([]proxySetting, error)
	read(context.Context, []proxySetting) ([]proxySetting, error)
	write(context.Context, []proxySetting) error
}

type desktopProxyRecord struct {
	Backend string
	Address string
	Before  []proxySetting
	Applied []proxySetting
}

type desktopProxyState struct {
	path          string
	backend       desktopProxyBackend
	unavailable   error
	active        string
	recoveryError error
}

type desktopProxyStatus struct {
	Available      bool   `json:"available"`
	Enabled        bool   `json:"enabled"`
	Address        string `json:"address,omitempty"`
	RestorePending bool   `json:"restore_pending,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

func newDesktopProxyState(dir string) desktopProxyState {
	backend, err := openDesktopProxyBackend("")
	return desktopProxyState{path: filepath.Join(dir, "system-proxy-restore.json"), backend: backend, unavailable: err}
}

func (s *desktopProxyState) status() desktopProxyStatus {
	state := desktopProxyStatus{Available: s.backend != nil, Enabled: s.active != "", Address: s.active}
	switch {
	case s.recoveryError != nil:
		state.RestorePending = true
		state.Reason = fmt.Sprintf("恢复原系统代理设置失败: %v", s.recoveryError)
	case s.unavailable != nil:
		state.Reason = s.unavailable.Error()
	}
	return state
}

func (s *desktopProxyState) enable(ctx context.Context, address string) error {
	if s.backend == nil {
		return s.unavailable
	}
	if s.active == address && s.recoveryError == nil {
		return nil
	}
	if err := s.restore(ctx); err != nil {
		return fmt.Errorf("开启前无法恢复原系统代理设置: %w", err)
	}
	target, err := s.backend.plan(ctx, address)
	if err != nil {
		return err
	}
	before, err := s.backend.read(ctx, target)
	if err != nil {
		return err
	}
	record := desktopProxyRecord{Backend: s.backend.name(), Address: address, Before: before, Applied: target}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := privateWrite(s.path, raw); err != nil {
		return err
	}
	if err := fileutil.SyncDir(filepath.Dir(s.path)); err != nil {
		return err
	}
	if err := s.apply(ctx, target); err != nil {
		// A disconnected caller must not leave partially written OS settings.
		cleanup, cancel := desktopProxyWriteContext()
		defer cancel()
		return errors.Join(err, s.restore(cleanup))
	}
	s.active = address
	return nil
}

func (s *desktopProxyState) apply(ctx context.Context, target []proxySetting) error {
	if err := s.backend.write(ctx, target); err != nil {
		return err
	}
	actual, err := s.backend.read(ctx, target)
	if err != nil {
		return err
	}
	if !slices.Equal(actual, target) {
		return fmt.Errorf("系统代理设置未生效，请检查系统权限或代理策略")
	}
	return nil
}

func (s *desktopProxyState) restore(ctx context.Context) error {
	err := s.restoreRecord(ctx)
	s.recoveryError = err
	if err == nil {
		s.active = ""
	}
	return err
}

func (s *desktopProxyState) restoreRecord(ctx context.Context) error {
	if err := fileutil.CheckPrivateFile(s.path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}
	var record desktopProxyRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return err
	}
	if record.Backend == "" || record.Address == "" || len(record.Before) == 0 || len(record.Before) != len(record.Applied) {
		return fmt.Errorf("系统代理恢复记录无效")
	}
	for i, entry := range record.Before {
		if entry.Scope != record.Applied[i].Scope || entry.Key != record.Applied[i].Key {
			return fmt.Errorf("系统代理恢复记录不匹配")
		}
	}

	backend := s.backend
	if backend == nil || backend.name() != record.Backend {
		backend, err = openDesktopProxyBackend(record.Backend)
		if err != nil {
			return err
		}
	}
	actual, err := backend.read(ctx, record.Applied)
	if err != nil {
		return err
	}
	// Restore only values still owned by this app. Reverse the order so
	// selector flags are restored before the individual proxy addresses.
	var restore []proxySetting
	for i := len(actual) - 1; i >= 0; i-- {
		if actual[i] == record.Applied[i] && actual[i] != record.Before[i] {
			restore = append(restore, record.Before[i])
		}
	}
	if len(restore) > 0 {
		if err := backend.write(ctx, restore); err != nil {
			return err
		}
		after, err := backend.read(ctx, restore)
		if err != nil {
			return err
		}
		if !slices.Equal(after, restore) {
			return fmt.Errorf("原系统代理设置未能恢复")
		}
	}
	return os.Remove(s.path)
}
