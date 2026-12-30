package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

type lockHandle struct {
	file *os.File
}

// acquireLock 用操作系统文件锁（Windows LockFileEx / Unix flock）建立跨进程互斥：
// 锁随进程句柄存在，持有者崩溃或被强杀时内核立即回收，不存在陈旧锁与抢占。
// 超过 wait 未拿到锁返回 errLockBusy；wait<=0 时只尝试一次。
func acquireLock(root string, wait time.Duration) (*lockHandle, error) {
	dir := cacheDir(root)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	p := filepath.Join(dir, "refresh.lock")
	deadline := time.Now().Add(wait)
	for {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			return nil, err
		}
		ok, lerr := tryLockFile(f)
		if lerr != nil {
			f.Close()
			return nil, lerr
		}
		if ok {
			// 锁文件内容仅用于排查“谁在构建”，不参与互斥判定。
			_ = f.Truncate(0)
			_, _ = f.Seek(0, 0)
			_ = json.NewEncoder(f).Encode(map[string]any{
				"pid":     os.Getpid(),
				"created": time.Now().Format(time.RFC3339),
			})
			return &lockHandle{file: f}, nil
		}
		f.Close()
		if time.Now().After(deadline) {
			return nil, errLockBusy
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func releaseLock(h *lockHandle) {
	if h == nil || h.file == nil {
		return
	}
	unlockFile(h.file)
	_ = h.file.Close()
}

// cleanupTempFiles 在持锁状态下清理上次异常退出残留的临时文件。
func cleanupTempFiles(root string) {
	matches, _ := filepath.Glob(filepath.Join(cacheDir(root), "*.tmp"))
	for _, m := range matches {
		_ = os.Remove(m)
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
