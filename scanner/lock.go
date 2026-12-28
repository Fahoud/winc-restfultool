package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

type lockHandle struct {
	path string
}

// acquireLock 用独占创建建立跨进程互斥锁；wait>0 时轮询等待最多 wait。
// 超过 60 秒未释放的锁视为陈旧并抢占一次。
func acquireLock(root string, wait time.Duration) (*lockHandle, error) {
	dir := cacheDir(root)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	p := filepath.Join(dir, "refresh.lock")
	deadline := time.Now().Add(wait)
	for {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_ = json.NewEncoder(f).Encode(map[string]any{
				"pid":     os.Getpid(),
				"created": time.Now().Format(time.RFC3339),
			})
			_ = f.Close()
			return &lockHandle{path: p}, nil
		}
		info, statErr := os.Stat(p)
		if statErr == nil && time.Since(info.ModTime()) > 60*time.Second {
			_ = os.Remove(p)
			continue
		}
		if time.Now().After(deadline) {
			return nil, os.ErrExist
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func releaseLock(h *lockHandle) {
	if h != nil {
		_ = os.Remove(h.path)
	}
}

func updateState(root string, err error) {
	dir := cacheDir(root)
	if e := os.MkdirAll(dir, 0o755); e != nil {
		return
	}
	st := refreshState{LastCheckedAtUnixNano: time.Now().UnixNano()}
	if err != nil {
		st.LastError = err.Error()
	}
	if info, e := os.Stat(cachePath(root)); e == nil {
		var cache cacheFile
		if data, e := os.ReadFile(cachePath(root)); e == nil && json.Unmarshal(data, &cache) == nil {
			st.LastDurationMs = cache.Stats.DurationMs
		}
		_ = info
	}
	data, e := json.Marshal(st)
	if e != nil {
		return
	}
	tmp, e := os.CreateTemp(dir, "state-*.tmp")
	if e != nil {
		return
	}
	name := tmp.Name()
	if _, e := tmp.Write(append(data, '\n')); e != nil {
		tmp.Close()
		os.Remove(name)
		return
	}
	_ = tmp.Close()
	_ = os.Rename(name, statePath(root))
	_ = filepath.Base(statePath(root))
}
