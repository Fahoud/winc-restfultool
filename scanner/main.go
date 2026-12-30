package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

const cacheVersion = 4
const coldStartBudget = 5 * time.Second
const checkThrottle = 2 * time.Second
const maxCandidates = 5000
const maxLabelRunes = 200
const maxCachedFileBytes = 2 << 20    // 2 MB
const maxCachedTotalBytes = 128 << 20 // 128 MB

type Entry struct {
	Value      string `json:"value"`
	Label      string `json:"-"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	Module     string `json:"module"`
	Controller string `json:"controller"`
	Unresolved bool   `json:"unresolved,omitempty"`
}

type scanStats struct {
	JavaFiles  int   `json:"javaFiles"`
	Endpoints  int   `json:"endpoints"`
	Unresolved int   `json:"unresolved"`
	DurationMs int64 `json:"durationMs"`
	Truncated  bool  `json:"truncated"`
	Changed    int   `json:"changedFiles"`
	Parsed     int   `json:"parsedFiles"`
	Full       bool  `json:"full"`
}

type pomRecord struct {
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	ModTime    int64  `json:"mtime"`
	ArtifactID string `json:"artifactId"`
}

type fileRecord struct {
	Path     string              `json:"path"`
	Size     int64               `json:"size"`
	ModTime  int64               `json:"mtime"`
	Module   string              `json:"module"`
	MetaDefs map[string][]string `json:"metaDefs,omitempty"`
	Entries  []Entry             `json:"entries,omitempty"`
}

type cacheFile struct {
	Version               int          `json:"version"`
	GeneratedAt           string       `json:"generatedAt"`
	Stats                 scanStats    `json:"stats"`
	ControllerAnnotations []string     `json:"controllerAnnotations"`
	Poms                  []pomRecord  `json:"poms"`
	Files                 []fileRecord `json:"files"`
}

type refreshState struct {
	LastCheckedAtUnixNano int64  `json:"lastCheckedAtUnixNano"`
	LastDurationMs        int64  `json:"lastDurationMs"`
	LastError             string `json:"lastError"`
}

func cacheDir(root string) string {
	return filepath.Join(root, ".winc", "restful-tool")
}

func cachePath(root string) string {
	return filepath.Join(cacheDir(root), "index.json")
}

func statePath(root string) string {
	return filepath.Join(cacheDir(root), "refresh.state")
}

func loadCache(root string) (*cacheFile, error) {
	data, err := os.ReadFile(cachePath(root))
	if err != nil {
		return nil, err
	}
	var cache cacheFile
	if err := json.Unmarshal(data, &cache); err != nil {
		return nil, &cacheContentError{cause: fmt.Errorf("缓存 JSON 解析失败: %w", err)}
	}
	if cache.Version != cacheVersion {
		return nil, &cacheContentError{cause: fmt.Errorf("缓存版本 %d 与当前版本 %d 不符", cache.Version, cacheVersion)}
	}
	if err := validateCacheEntries(&cache); err != nil {
		return nil, &cacheContentError{cause: err}
	}
	return &cache, nil
}

// validateCacheEntries 把工作区缓存视为不可信数据：逐条校验文件路径与定位值，
// 任何非法条目都使整份缓存作废并触发重建，避免被伪造的缓存驱动越界定位或展示伪造内容。
func validateCacheEntries(cache *cacheFile) error {
	for fi := range cache.Files {
		rec := &cache.Files[fi]
		if _, err := validateEndpointRelPath(rec.Path); err != nil {
			return fmt.Errorf("缓存文件路径无效: %w", err)
		}
		for ei := range rec.Entries {
			entry := &rec.Entries[ei]
			relPath, _, err := parseEndpoint(entry.Value)
			if err != nil {
				return fmt.Errorf("缓存条目定位值无效: %w", err)
			}
			if _, err := validateEndpointRelPath(relPath); err != nil {
				return fmt.Errorf("缓存条目定位路径无效: %w", err)
			}
			if !validHTTPMethods[entry.Method] {
				return fmt.Errorf("缓存条目 HTTP 方法无效: %q", entry.Method)
			}
		}
	}
	return nil
}

func writeCache(root string, cache *cacheFile) error {
	dir := cacheDir(root)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	cache.Version = cacheVersion
	cache.GeneratedAt = time.Now().Format(time.RFC3339)
	if cache.Poms == nil {
		cache.Poms = []pomRecord{}
	}
	if cache.Files == nil {
		cache.Files = []fileRecord{}
	}
	payload, err := json.Marshal(cache)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "index-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(append(payload, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, cachePath(root)); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func sortedAnnotationNames(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func controllerAnnotationSet(metaDefs map[string][]string) map[string]bool {
	set := map[string]bool{"Controller": true, "RestController": true}
	changed := true
	for changed {
		changed = false
		for name, parents := range metaDefs {
			if set[name] {
				continue
			}
			for _, parent := range parents {
				if set[parent] {
					set[name] = true
					changed = true
					break
				}
			}
		}
	}
	return set
}

func readFileForScan(abs string, size int64, retained *atomic.Int64) ([]byte, bool, error) {
	if size > maxCachedFileBytes || retained.Load() > maxCachedTotalBytes {
		return nil, false, nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, false, err
	}
	retained.Add(int64(len(data)))
	return data, true, nil
}

func parallelMap(n, workers int, fn func(i int)) {
	if n == 0 {
		return
	}
	if workers <= 1 || n == 1 {
		for i := 0; i < n; i++ {
			fn(i)
		}
		return
	}
	if workers > n {
		workers = n
	}
	ch := make(chan int)
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for i := range ch {
				fn(i)
			}
		}()
	}
	for i := 0; i < n; i++ {
		ch <- i
	}
	close(ch)
	wg.Wait()
}

type scanResult struct {
	Cache    *cacheFile
	Entries  []Entry
	Changed  int
	Parsed   int
	Full     bool
	Duration time.Duration
}

type scanWorkItem struct {
	stamp   fileStamp
	abs     string
	data    []byte
	kept    bool
	changed bool
}

// buildIndex 按缓存差量构建索引；old==nil 或 full==true 时全量重建。
// ctx 取消时中止构建并返回 ctx.Err()，不写入半成品缓存。
func buildIndex(ctx context.Context, root string, old *cacheFile, full bool) (*scanResult, error) {
	start := time.Now()
	src, err := collectSourceFiles(root)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if old != nil && old.Stats.Truncated != src.Truncated {
		full = true
	}

	oldPoms := map[string]pomRecord{}
	oldFiles := map[string]fileRecord{}
	if old != nil && !full {
		for _, p := range old.Poms {
			oldPoms[p.Path] = p
		}
		for _, f := range old.Files {
			oldFiles[f.Path] = f
		}
	}

	// 1. pom 差量与模块映射（若 pom 变化则重算模块名，不重新解析 Java）。
	pomChanged := full
	pomDirs := map[string]string{}
	for _, p := range src.Poms {
		abs := filepath.Join(root, filepath.FromSlash(p.Path))
		dir := filepath.ToSlash(filepath.Dir(p.Path))
		if prev, ok := oldPoms[p.Path]; ok && !full && prev.Size == p.Size && prev.ModTime == p.ModTime {
			pomDirs[dir] = prev.ArtifactID
		} else {
			pomChanged = true
			pomDirs[dir] = parsePomArtifactID(abs)
		}
	}
	if !pomChanged && len(oldPoms) != len(src.Poms) {
		pomChanged = true
	}

	// 2. java 差量。
	javaCount := len(src.Java)
	items := make([]scanWorkItem, javaCount)
	srcPaths := make(map[string]struct{}, javaCount)
	for _, st := range src.Java {
		srcPaths[st.Path] = struct{}{}
	}
	changedCount := 0
	for i, st := range src.Java {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		abs := filepath.Join(root, filepath.FromSlash(st.Path))
		prev, ok := oldFiles[st.Path]
		changed := full || !ok || prev.Size != st.Size || prev.ModTime != st.ModTime
		if !changed {
			items[i] = scanWorkItem{stamp: st, abs: abs}
			continue
		}
		changedCount++
		items[i] = scanWorkItem{stamp: st, abs: abs, changed: true}
	}
	// 缓存中存在、磁盘上消失的文件计入变化数（记录随 src 列表重组而自然移除）。
	for path := range oldFiles {
		if _, ok := srcPaths[path]; !ok {
			changedCount++
		}
	}

	workers := runtime.GOMAXPROCS(0)
	if workers > 16 {
		workers = 16
	}
	if workers < 1 {
		workers = 1
	}

	// 3. 阶段 A：并发读取全部变更文件（按上限驻留内存）并提取 @interface 定义。
	// 读失败的文件保留空数据，由阶段 B 重读；仍失败则中止构建，避免破坏缓存。
	retained := &atomic.Int64{}
	var metaMu sync.Mutex
	metaDefs := map[string][]string{}
	parallelMap(javaCount, workers, func(i int) {
		if ctx.Err() != nil || !items[i].changed {
			return
		}
		data, kept, err := readFileForScan(items[i].abs, items[i].stamp.Size, retained)
		if err != nil {
			return
		}
		items[i].data = data
		items[i].kept = kept
		if kept && bytes.Contains(data, []byte("@interface")) {
			defs := parseMetaDefsFromData(data)
			metaMu.Lock()
			for name, parents := range defs {
				metaDefs[name] = parents
			}
			metaMu.Unlock()
		}
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 合并未变更文件的 metaDefs，重算生效的 Controller 注解集合。
	var oldAnnotations []string
	if old != nil && !full {
		oldAnnotations = old.ControllerAnnotations
		buildItemIndex := make(map[string]int, javaCount)
		for i := range items {
			buildItemIndex[items[i].stamp.Path] = i
		}
		for _, rec := range old.Files {
			if len(rec.MetaDefs) == 0 {
				continue
			}
			if idx, ok := buildItemIndex[rec.Path]; ok && !items[idx].changed {
				for name, parents := range rec.MetaDefs {
					metaDefs[name] = parents
				}
			}
		}
	}
	controllerSet := controllerAnnotationSet(metaDefs)
	annotationsChanged := !stringSlicesEqual(oldAnnotations, sortedAnnotationNames(controllerSet))
	if annotationsChanged && old != nil && !full {
		// 自定义元注解定义变化：升级为全量重解析。
		full = true
		changedCount = javaCount
		for i := range items {
			items[i].changed = true
		}
	}

	// 4. 阶段 B：按 Controller 注解预筛，只对疑似 Controller 的文件完整解析。
	// 数据未驻留的文件在此处直接读盘；空文件（长度 0）同样产出正常记录。
	// 任何读盘失败都中止构建并保留旧缓存。
	annotationTags := make([][]byte, 0, len(controllerSet))
	for name := range controllerSet {
		annotationTags = append(annotationTags, []byte("@"+name))
	}
	records := make([]fileRecord, javaCount)
	parseCount := 0
	var recMu sync.Mutex
	var readFailure error
	parallelMap(javaCount, workers, func(i int) {
		if ctx.Err() != nil || !items[i].changed {
			return
		}
		st := items[i].stamp
		data := items[i].data
		if !items[i].kept {
			var rerr error
			data, rerr = os.ReadFile(items[i].abs)
			if rerr != nil {
				recMu.Lock()
				if readFailure == nil {
					readFailure = fmt.Errorf("读取 %s 失败: %w", st.Path, rerr)
				}
				recMu.Unlock()
				return
			}
		}
		needsFullParse := false
		for _, tag := range annotationTags {
			if bytes.Contains(data, tag) {
				needsFullParse = true
				break
			}
		}
		rec := fileRecord{
			Path:    st.Path,
			Size:    st.Size,
			ModTime: st.ModTime,
			Module:  resolveModule(st.Path, pomDirs),
			Entries: []Entry{},
		}
		if defs := parseMetaDefsFromData(data); len(defs) > 0 {
			rec.MetaDefs = defs
		}
		if needsFullParse {
			rec.Entries = parseControllerFile(st.Path, rec.Module, data, controllerSet)
			recMu.Lock()
			parseCount++
			recMu.Unlock()
		}
		records[i] = rec
	})
	if readFailure != nil {
		return nil, readFailure
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 5. 合并未变更文件记录（pom 变化时只重算 module 与 entry.Module）。
	for i := range items {
		if items[i].changed {
			continue
		}
		rec := oldFiles[items[i].stamp.Path]
		if pomChanged {
			rec.Module = resolveModule(rec.Path, pomDirs)
			for j := range rec.Entries {
				rec.Entries[j].Module = rec.Module
			}
		}
		records[i] = rec
	}

	// 6. 组装缓存与扁平化 entries。
	files := make([]fileRecord, 0, javaCount)
	entries := make([]Entry, 0)
	unresolved := 0
	for _, rec := range records {
		files = append(files, rec)
		for _, e := range rec.Entries {
			entries = append(entries, e)
			if e.Unresolved {
				unresolved++
			}
		}
	}
	poms := make([]pomRecord, 0, len(src.Poms))
	for _, p := range src.Poms {
		poms = append(poms, pomRecord{Path: p.Path, Size: p.Size, ModTime: p.ModTime, ArtifactID: pomDirs[filepath.ToSlash(filepath.Dir(p.Path))]})
	}
	elapsed := time.Since(start)
	cache := &cacheFile{
		Version:     cacheVersion,
		GeneratedAt: time.Now().Format(time.RFC3339),
		Stats: scanStats{
			JavaFiles:  javaCount,
			Endpoints:  len(entries),
			Unresolved: unresolved,
			DurationMs: elapsed.Milliseconds(),
			Truncated:  src.Truncated,
			Changed:    changedCount,
			Parsed:     parseCount,
			Full:       full,
		},
		ControllerAnnotations: sortedAnnotationNames(controllerSet),
		Poms:                  poms,
		Files:                 files,
	}
	return &scanResult{
		Cache:    cache,
		Entries:  entries,
		Changed:  changedCount,
		Parsed:   parseCount,
		Full:     full,
		Duration: elapsed,
	}, nil
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func loadEntriesFromCache(cache *cacheFile) []Entry {
	var entries []Entry
	for _, rec := range cache.Files {
		entries = append(entries, rec.Entries...)
	}
	return entries
}

func loadOrBuildEntries(root string, allowBackground bool) ([]Entry, error) {
	cache, err := loadCacheWithRetry(root)
	if err == nil {
		if allowBackground && shouldTriggerCheck(root) {
			startBackgroundCheck(root)
		}
		return loadEntriesFromCache(cache), nil
	}
	// 无缓存：在 5s 预算内同步构建；超预算转后台并返回空。
	ctx, cancel := context.WithTimeout(context.Background(), coldStartBudget)
	defer cancel()
	lock, lockErr := acquireLock(root, 0)
	if lockErr != nil {
		if errors.Is(lockErr, errLockBusy) && shouldTriggerCheck(root) {
			startBackgroundCheck(root)
		}
		return []Entry{}, lockErr
	}
	// 持锁后立即写入本次校验时间，既能在长耗时冷启动期间抑制其他 provider
	// 反复派生后台 check，也让随后启动的 check 不会被误判为重复校验。
	updateState(root, nil)
	cleanupTempFiles(root)
	res, buildErr := buildIndex(ctx, root, nil, true)
	if buildErr != nil {
		updateState(root, buildErr)
		// 先释放锁再拉起后台，后台进程才能立即接手。
		releaseLock(lock)
		fmt.Fprintln(os.Stderr, "冷启动索引构建未完成，已转后台:", buildErr)
		startBackgroundCheck(root)
		return []Entry{}, nil
	}
	res.Cache.Stats.DurationMs = res.Duration.Milliseconds()
	if werr := writeCache(root, res.Cache); werr != nil {
		updateState(root, werr)
		releaseLock(lock)
		return res.Entries, werr
	}
	updateState(root, nil)
	releaseLock(lock)
	return res.Entries, nil
}

func shouldTriggerCheck(root string) bool {
	data, err := os.ReadFile(statePath(root))
	if err != nil {
		return true
	}
	var st refreshState
	if json.Unmarshal(data, &st) != nil {
		return true
	}
	now := time.Now()
	last := time.Unix(0, st.LastCheckedAtUnixNano)
	if last.After(now) {
		// 未来时间视为伪造或时钟异常，立即触发校验。
		return true
	}
	return now.Sub(last) >= checkThrottle
}

func startBackgroundCheck(root string) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	devnull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return
	}
	defer devnull.Close()
	cmd := exec.Command(exe, "--mode", "check", root)
	// 后台进程不得继承调用方（Winc/控制台）的标准句柄，否则调用方会一直等到
	// 后台校验结束才看到输出结束，甚至管道死锁。
	cmd.Stdin = devnull
	cmd.Stdout = devnull
	cmd.Stderr = devnull
	detachBackground(cmd)
	_ = cmd.Start()
	// 不等待子进程；释放 Go 侧句柄。
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
}

// loadCacheWithRetry 读取缓存；文件读取失败（如与写入方或杀软瞬时争用）时短暂重试。
// 文件不存在、版本不符或 JSON 损坏不重试，直接返回错误。
func loadCacheWithRetry(root string) (*cacheFile, error) {
	cache, err := loadCache(root)
	if err == nil {
		return cache, nil
	}
	if errors.Is(err, fs.ErrNotExist) || isCacheContentError(err) {
		return nil, err
	}
	// 其余情况（如瞬时共享冲突）短暂重试。
	var lastErr = err
	for attempt := 0; attempt < 3; attempt++ {
		time.Sleep(25 * time.Millisecond)
		cache, err = loadCache(root)
		if err == nil {
			return cache, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// isCacheContentError 判断缓存读取错误是否为内容问题（版本/格式），这类错误重试无意义。
type cacheContentError struct{ cause error }

func (e *cacheContentError) Error() string { return e.cause.Error() }

func isCacheContentError(err error) bool {
	var content *cacheContentError
	return errors.As(err, &content)
}

// shouldSkipCheckSince 判断是否有其他进程在 since 之后已经完成过一次校验。
// 调用方必须在持有构建锁时调用，用于避免多个排队等待的 check 依次重复构建。
// 未来时间戳（伪造或时钟回绕）不视为已完成校验。
func shouldSkipCheckSince(root string, since time.Time) bool {
	if since.IsZero() {
		return false
	}
	data, err := os.ReadFile(statePath(root))
	if err != nil {
		return false
	}
	var st refreshState
	if json.Unmarshal(data, &st) != nil {
		return false
	}
	last := time.Unix(0, st.LastCheckedAtUnixNano)
	if last.Before(since) || last.After(time.Now()) {
		return false
	}
	return true
}

func rebuildCache(root string, full bool, lockWait time.Duration, skipIfCheckedSince time.Time) (*scanResult, error) {
	lock, err := acquireLock(root, lockWait)
	if err != nil {
		if !errors.Is(err, errLockBusy) {
			// 权限、只读目录等真实错误也要落盘，避免后台或下一次校验无迹可查。
			updateState(root, err)
		}
		return nil, err
	}
	defer releaseLock(lock)
	if shouldSkipCheckSince(root, skipIfCheckedSince) {
		return nil, errCheckFresh
	}
	// 拿到锁即标记校验开始：长耗时构建期间其他 provider 不必再派生后台 check。
	updateState(root, nil)
	cleanupTempFiles(root)
	var old *cacheFile
	if !full {
		old, _ = loadCacheWithRetry(root)
		if old == nil {
			// 没有可用缓存：退化为全量。
			old = nil
			full = true
		}
	}
	res, err := buildIndex(context.Background(), root, old, full)
	if err != nil {
		updateState(root, err)
		return nil, err
	}
	res.Cache.Stats.DurationMs = res.Duration.Milliseconds()
	if err := writeCache(root, res.Cache); err != nil {
		updateState(root, err)
		return nil, err
	}
	updateState(root, nil)
	return res, nil
}

// errLockBusy 表示已有另一个进程在构建索引。
var errLockBusy = errors.New("另一个索引构建正在进行")

// errCheckFresh 表示排队等待期间已有其他进程完成校验，本次无需重复构建。
var errCheckFresh = errors.New("索引已由其他进程完成校验")

func refresh(root string) {
	res, err := rebuildCache(root, true, 5*time.Second, time.Time{})
	if err != nil {
		if errors.Is(err, errLockBusy) {
			fmt.Fprintln(os.Stderr, "后台索引校验进行中，请稍后重试。")
		} else {
			fmt.Fprintln(os.Stderr, "刷新失败:", err)
		}
		os.Exit(1)
	}
	stats := res.Cache.Stats
	rel := filepath.ToSlash(filepath.Join(".winc", "restful-tool", "index.json"))
	fmt.Printf("刷新完成：%d 个接口，耗时 %d ms，扫描 %d 个文件（重解析 %d 个），缓存 %s\n",
		stats.Endpoints, res.Duration.Milliseconds(), stats.JavaFiles, res.Parsed, rel)
}

func check(root string) {
	// 短暂等待：冷启动前台 5 秒预算刚结束释放锁时，后台可立即接手。
	startedAt := time.Now()
	res, err := rebuildCache(root, false, 2*time.Second, startedAt)
	if errors.Is(err, errLockBusy) || errors.Is(err, errCheckFresh) {
		// 已有校验在跑，或排队期间其他进程已完成校验，本次直接退出。
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "索引校验失败:", err)
		os.Exit(1)
	}
	stats := res.Cache.Stats
	fmt.Printf("索引校验完成：%d 个接口，变化 %d 个文件，耗时 %d ms\n",
		stats.Endpoints, stats.Changed, res.Duration.Milliseconds())
}

func entryLabel(e Entry) string {
	pathText := e.Path
	if e.Unresolved {
		pathText = "[路径未解析] " + pathText
	}
	return sanitizeField(e.Method + " " + pathText)
}

func entryDetail(e Entry) string {
	return sanitizeField(e.Module + " · " + e.Controller + " · " + e.Value)
}

func normalize(text string) []rune {
	out := make([]rune, 0, len(text))
	for _, r := range text {
		lr := unicode.ToLower(r)
		if unicode.IsLetter(lr) || unicode.IsDigit(lr) {
			out = append(out, lr)
		}
	}
	return out
}

func queryTerms(keyword string) [][]rune {
	var terms [][]rune
	for _, word := range strings.Fields(keyword) {
		term := normalize(word)
		if len(term) > 0 {
			terms = append(terms, term)
		}
	}
	return terms
}

func runesEqual(a, b []rune) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func hasPrefix(path, prefix []rune) bool {
	if len(prefix) > len(path) {
		return false
	}
	for i := range prefix {
		if path[i] != prefix[i] {
			return false
		}
	}
	return true
}

func indexRunes(path, query []rune) int {
	if len(query) == 0 {
		return 0
	}
	if len(query) > len(path) {
		return -1
	}
	for i := 0; i+len(query) <= len(path); i++ {
		ok := true
		for j := range query {
			if path[i+j] != query[j] {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func subsequenceSpan(path, query []rune) (first, last int, ok bool) {
	if len(query) == 0 {
		return 0, 0, true
	}
	q := 0
	first = -1
	last = -1
	for i, r := range path {
		if r == query[q] {
			if q == 0 {
				first = i
			}
			last = i
			q++
			if q == len(query) {
				return first, last, true
			}
		}
	}
	return 0, 0, false
}

// score returns a quality tier (0 exact, 1 prefix, 2 contiguous substring, 3 subsequence)
// and a match span used as a tighter-is-better tiebreaker.
func score(entry Entry, terms [][]rune) (tier int, span int, ok bool) {
	if len(terms) == 0 {
		return 0, 0, true
	}
	path := normalize(entry.Path)
	overallTier := 0
	totalSpan := 0
	for _, term := range terms {
		var termTier, termSpan int
		switch {
		case runesEqual(path, term):
			termTier, termSpan = 0, len(term)
		case hasPrefix(path, term):
			termTier, termSpan = 1, len(term)
		case indexRunes(path, term) >= 0:
			termTier, termSpan = 2, len(term)
		default:
			first, last, found := subsequenceSpan(path, term)
			if !found {
				return 0, 0, false
			}
			termTier, termSpan = 3, last-first+1
		}
		if termTier > overallTier {
			overallTier = termTier
		}
		totalSpan += termSpan
	}
	return overallTier, totalSpan, true
}

var methodOrder = map[string]int{
	"GET": 0, "POST": 1, "PUT": 2, "PATCH": 3, "DELETE": 4, "ANY": 5,
}

// validHTTPMethods 是缓存校验允许的 HTTP 方法集合，与扫描器产出保持一致。
var validHTTPMethods = map[string]bool{
	"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true,
	"HEAD": true, "OPTIONS": true, "TRACE": true, "ANY": true,
}

func methodRank(method string) int {
	if rank, ok := methodOrder[method]; ok {
		return rank
	}
	return 6
}

func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit-1]) + "…"
}

func filterEntries(entries []Entry, keyword string) []Entry {
	terms := queryTerms(keyword)
	type ranked struct {
		entry Entry
		tier  int
		span  int
	}
	matches := make([]ranked, 0, len(entries))
	for _, entry := range entries {
		if entry.Unresolved && len(terms) > 0 {
			continue
		}
		tier, span, ok := score(entry, terms)
		if ok {
			matches = append(matches, ranked{entry: entry, tier: tier, span: span})
		}
	}
	if len(terms) == 0 {
		sort.SliceStable(matches, func(i, j int) bool {
			a, b := matches[i].entry, matches[j].entry
			if a.Unresolved != b.Unresolved {
				return !a.Unresolved
			}
			if a.Module != b.Module {
				return a.Module < b.Module
			}
			if a.Path != b.Path {
				return a.Path < b.Path
			}
			if methodRank(a.Method) != methodRank(b.Method) {
				return methodRank(a.Method) < methodRank(b.Method)
			}
			return a.Value < b.Value
		})
	} else {
		sort.SliceStable(matches, func(i, j int) bool {
			a, b := matches[i], matches[j]
			if a.tier != b.tier {
				return a.tier < b.tier
			}
			if a.span != b.span {
				return a.span < b.span
			}
			if len([]rune(a.entry.Path)) != len([]rune(b.entry.Path)) {
				return len([]rune(a.entry.Path)) < len([]rune(b.entry.Path))
			}
			if a.entry.Module != b.entry.Module {
				return a.entry.Module < b.entry.Module
			}
			if a.entry.Path != b.entry.Path {
				return a.entry.Path < b.entry.Path
			}
			return methodRank(a.entry.Method) < methodRank(b.entry.Method)
		})
	}
	result := make([]Entry, 0, len(matches))
	for _, match := range matches {
		result = append(result, match.entry)
		if len(result) >= maxCandidates {
			break
		}
	}
	return result
}

func discover(root, keyword string) {
	entries, cacheErr := loadOrBuildEntries(root, false)
	reportLoadError(cacheErr)
	for _, entry := range filterEntries(entries, keyword) {
		fmt.Printf("%s\t%s\n", entry.Value, truncateRunes(discoverLabel(entry), maxLabelRunes))
	}
}

// discoverLabel 保持旧版 discover 输出格式：`<METHOD> <path> · <module> · <controller> · <value>`，
// 未解析路径在最前面追加 `[路径未解析] `。
func discoverLabel(e Entry) string {
	text := fmt.Sprintf("%s %s · %s · %s · %s", e.Method, e.Path, e.Module, e.Controller, e.Value)
	if e.Unresolved {
		text = "[路径未解析] " + text
	}
	return sanitizeField(text)
}

// reportLoadError 统一输出缓存读取/构建阶段的错误；真实错误不再伪装成“构建进行中”。
func reportLoadError(err error) {
	if err == nil {
		return
	}
	if errors.Is(err, errLockBusy) {
		fmt.Fprintln(os.Stderr, "另一个索引构建正在进行，本次返回空列表。")
		return
	}
	fmt.Fprintln(os.Stderr, "索引构建或缓存写入异常:", err)
}

func sanitizeField(text string) string {
	return strings.NewReplacer("\t", " ", "\r", " ", "\n", " ").Replace(text)
}

func provider(root, keyword string) {
	entries, cacheErr := loadOrBuildEntries(root, true)
	reportLoadError(cacheErr)
	for _, entry := range filterEntries(entries, keyword) {
		fmt.Printf("%s\t%s\t%s\n", sanitizeField(entry.Value), entryLabel(entry), entryDetail(entry))
	}
}

func parseEndpoint(endpoint string) (relPath string, line int, err error) {
	if strings.TrimSpace(endpoint) == "" {
		return "", 0, errors.New("未选择接口，请先选择一项后再定位。")
	}
	idx := strings.LastIndex(endpoint, ":")
	if idx <= 0 || idx == len(endpoint)-1 {
		return "", 0, fmt.Errorf("接口值格式无效（应为 相对路径:行号）：%q", endpoint)
	}
	relPath = strings.TrimSpace(endpoint[:idx])
	line, err = strconv.Atoi(strings.TrimSpace(endpoint[idx+1:]))
	if err != nil || line <= 0 {
		return "", 0, fmt.Errorf("行号无效：%q", endpoint[idx+1:])
	}
	return relPath, line, nil
}

// validateEndpointRelPath 校验接口定位路径必须是工作区内的 .java 相对路径，
// 拒绝绝对路径、盘符路径、.. 穿越等。返回 filepath.Clean 后的本地路径。
func validateEndpointRelPath(relPath string) (string, error) {
	rel := strings.TrimSpace(relPath)
	if rel == "" {
		return "", errors.New("接口路径为空")
	}
	cleaned := filepath.Clean(filepath.FromSlash(rel))
	sep := string(filepath.Separator)
	if cleaned == "." || cleaned == ".." || filepath.IsAbs(cleaned) ||
		filepath.VolumeName(cleaned) != "" || strings.HasPrefix(cleaned, sep) {
		return "", fmt.Errorf("接口路径必须是工作区内的相对路径：%q", relPath)
	}
	if strings.HasPrefix(cleaned, ".."+sep) {
		return "", fmt.Errorf("接口路径越出工作区：%q", relPath)
	}
	if !strings.HasSuffix(strings.ToLower(cleaned), ".java") {
		return "", fmt.Errorf("目标不是 Java 源文件：%q", relPath)
	}
	return cleaned, nil
}

// resolveEndpointPath 校验相对路径并拼出工作区内的绝对路径，同时再次确认
// 路径确实位于根目录之下（防止不同平台的路径规范化差异绕过校验）。
func resolveEndpointPath(root, relPath string) (abs string, cleaned string, err error) {
	cleaned, err = validateEndpointRelPath(relPath)
	if err != nil {
		return "", "", err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", "", err
	}
	rootAbs = filepath.Clean(rootAbs)
	abs = filepath.Join(rootAbs, cleaned)
	within, relErr := filepath.Rel(rootAbs, abs)
	if relErr != nil || within == ".." || strings.HasPrefix(within, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("接口路径越出工作区：%q", relPath)
	}
	return abs, cleaned, nil
}

// ensureResolvedWithinRoot 解析符号链接/联接点后再次确认目标仍在工作区内，
// 防止工作区内的链接文件把定位引向工作区外的任意文件。
func ensureResolvedWithinRoot(root, abs string) error {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	rootResolved, err := filepath.EvalSymlinks(filepath.Clean(rootAbs))
	if err != nil {
		rootResolved = filepath.Clean(rootAbs)
	}
	targetResolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return fmt.Errorf("目标文件不存在：%s", abs)
	}
	rel, err := filepath.Rel(rootResolved, targetResolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("目标文件不在工作区内：%s", abs)
	}
	return nil
}

func buildWincURI(absSlash string, line int) string {
	u := url.URL{
		Scheme: "winc",
		Host:   "file",
		Path:   "/" + strings.TrimPrefix(absSlash, "/") + ":" + strconv.Itoa(line),
	}
	u.RawPath = escapeURIPath(u.Path)
	return u.String()
}

// escapeURIPath 对 URI 路径做比 net/url 默认更严格的百分号编码：
// 默认编码不会转义 &、;、'、(、) 等子分隔符，这里除字母数字与 -_.~/: 外全部编码，
// 避免下游任何 shell 或命令行解析把文件名中的元字符当作语法解释。
func escapeURIPath(p string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(p))
	for i := 0; i < len(p); i++ {
		c := p[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' || c == '/' || c == ':' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	return b.String()
}

func jumpTo(root, endpoint string) (string, error) {
	relPath, line, err := parseEndpoint(endpoint)
	if err != nil {
		return "", err
	}
	abs, cleaned, err := resolveEndpointPath(root, relPath)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil || info.IsDir() {
		return "", fmt.Errorf("目标文件不存在：%s", abs)
	}
	if err := ensureResolvedWithinRoot(root, abs); err != nil {
		return "", err
	}
	uri := buildWincURI(filepath.ToSlash(abs), line)
	if err := openURI(uri); err != nil {
		return "", fmt.Errorf("调用 Winc 打开失败：%v\nURI：%s", err, uri)
	}
	return cleaned, nil
}

func locate(root, endpoint string) {
	if _, err := jumpTo(root, endpoint); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func main() {
	args := os.Args[1:]
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: restful-tool.exe --mode <provider|discover|locate|refresh|check> <root> [query|endpoint]")
		os.Exit(1)
	}
	mode := args[0]
	if mode == "--mode" && len(args) >= 3 {
		mode = args[1]
		args = args[1:]
	}
	root := ""
	if len(args) >= 2 {
		root = args[1]
	}
	value := ""
	if len(args) >= 3 {
		value = strings.Join(args[2:], " ")
	}
	if root == "" {
		fmt.Fprintln(os.Stderr, "缺少工作区根目录参数")
		os.Exit(1)
	}
	switch mode {
	case "provider":
		provider(root, value)
	case "discover":
		discover(root, value)
	case "locate":
		locate(root, value)
	case "refresh":
		refresh(root)
	case "check":
		check(root)
	default:
		fmt.Fprintf(os.Stderr, "未知模式：%s\n", mode)
		os.Exit(1)
	}
}
