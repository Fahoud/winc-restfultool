package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// 排队等待的 check 拿到锁后，如果其他进程已经在它启动之后完成过校验，应直接跳过。
func TestShouldSkipCheckSince(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(cacheDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Now()
	updateState(root, nil)

	if !shouldSkipCheckSince(root, startedAt) {
		t.Fatal("其他进程已在本进程启动后完成校验，应跳过重复构建")
	}
	if shouldSkipCheckSince(root, time.Time{}) {
		t.Fatal("零值时间不应触发跳过逻辑")
	}
	later := time.Now().Add(time.Second)
	if shouldSkipCheckSince(root, later) {
		t.Fatal("状态时间早于本进程启动时间，不应跳过")
	}
}

// 未来时间戳（伪造或时钟异常）不能被当作“已完成校验”而跳过构建。
func TestShouldSkipCheckSinceRejectsFuture(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(cacheDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath(root), []byte(`{"lastCheckedAtUnixNano":`+
		strconv.FormatInt(time.Now().Add(time.Hour).UnixNano(), 10)+`}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if shouldSkipCheckSince(root, time.Now().Add(-time.Minute)) {
		t.Fatal("未来时间戳不应导致跳过校验")
	}
}

// 校验/构建开始时即写入状态，长耗时构建期间 provider 不应再次派生后台 check。
func TestRebuildCacheMarksStateAtStart(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root)
	if _, err := rebuildCache(root, false, time.Second, time.Time{}); err != nil {
		t.Fatalf("构建失败: %v", err)
	}
	if shouldTriggerCheck(root) {
		t.Fatal("刚完成校验后不应立即触发后台 check")
	}
}

// 加锁阶段的真实 I/O 错误不能被伪装成 errLockBusy。
func TestRebuildCachePropagatesLockError(t *testing.T) {
	root := t.TempDir()
	// 用普通文件占用 .winc 路径，使 cacheDir 的 MkdirAll 失败。
	if err := os.WriteFile(filepath.Join(root, ".winc"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := rebuildCache(root, true, 0, time.Time{})
	if err == nil {
		t.Fatal("期望返回锁目录创建失败错误")
	}
	if errors.Is(err, errLockBusy) {
		t.Fatalf("真实 I/O 错误不应被伪装为 errLockBusy: %v", err)
	}
}

// check 拿锁超时与跳过标记应可被调用方区分。
func TestRebuildCacheSkipWhenFresh(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root)
	startedAt := time.Now()
	updateState(root, nil)
	_, err := rebuildCache(root, false, 0, startedAt)
	if !errors.Is(err, errCheckFresh) {
		t.Fatalf("期望 errCheckFresh，得到: %v", err)
	}
	if _, statErr := os.Stat(cachePath(root)); statErr == nil {
		t.Fatal("跳过校验时不应写入缓存")
	}
}
