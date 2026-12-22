package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const cacheVersion = 2
const maxCandidates = 5000
const maxLabelRunes = 200

type Entry struct {
	Value      string `json:"value"`
	Label      string `json:"label"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	Module     string `json:"module"`
	Controller string `json:"controller"`
	Unresolved bool   `json:"unresolved,omitempty"`
}

type cacheFile struct {
	Version     int         `json:"version"`
	GeneratedAt string      `json:"generatedAt"`
	Stats       scanStats   `json:"stats"`
	Files       []fileStamp `json:"files"`
	Entries     []Entry     `json:"entries"`
}

func cachePath(root string) string {
	return filepath.Join(root, ".winc", "restful-tool", "index.json")
}

func loadOrBuildEntries(root string) ([]Entry, error) {
	path := cachePath(root)
	if data, err := os.ReadFile(path); err == nil {
		var cache cacheFile
		if json.Unmarshal(data, &cache) == nil && cache.Version == cacheVersion {
			stamps, truncated, stampErr := currentFingerprints(root)
			if stampErr == nil && truncated == cache.Stats.Truncated && stampsEqual(cache.Files, stamps) {
				return cache.Entries, nil
			}
		}
	}
	scan := scanWorkspace(root)
	writeErr := writeCache(path, scan.Entries, scan.Files, scan.Stats)
	return scan.Entries, writeErr
}

func writeCache(path string, entries []Entry, files []fileStamp, stats scanStats) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if entries == nil {
		entries = []Entry{}
	}
	if files == nil {
		files = []fileStamp{}
	}
	payload, err := json.MarshalIndent(cacheFile{
		Version:     cacheVersion,
		GeneratedAt: time.Now().Format(time.RFC3339),
		Stats:       stats,
		Files:       files,
		Entries:     entries,
	}, "", "  ")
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
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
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
	entries, cacheErr := loadOrBuildEntries(root)
	if cacheErr != nil {
		fmt.Fprintln(os.Stderr, "缓存写入失败（仍返回结果）:", cacheErr)
	}
	for _, entry := range filterEntries(entries, keyword) {
		fmt.Printf("%s\t%s\n", entry.Value, truncateRunes(entry.Label, maxLabelRunes))
	}
}

func sanitizeField(text string) string {
	return strings.NewReplacer("\t", " ", "\r", " ", "\n", " ").Replace(text)
}

func provider(root, keyword string) {
	entries, cacheErr := loadOrBuildEntries(root)
	if cacheErr != nil {
		fmt.Fprintln(os.Stderr, "缓存写入失败（仍返回结果）:", cacheErr)
	}
	for _, entry := range filterEntries(entries, keyword) {
		pathText := entry.Path
		if entry.Unresolved {
			pathText = "[路径未解析] " + pathText
		}
		label := sanitizeField(entry.Method + " " + pathText)
		detail := sanitizeField(entry.Module + " · " + entry.Controller + " · " + entry.Value)
		fmt.Printf("%s\t%s\t%s\n", sanitizeField(entry.Value), label, detail)
	}
}

func rebuildCache(root string) (int, time.Duration, error) {
	start := time.Now()
	_ = os.Remove(cachePath(root))
	scan := scanWorkspace(root)
	if err := writeCache(cachePath(root), scan.Entries, scan.Files, scan.Stats); err != nil {
		return 0, 0, err
	}
	return len(scan.Entries), time.Since(start), nil
}

func refresh(root string) {
	count, elapsed, err := rebuildCache(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "刷新失败:", err)
		os.Exit(1)
	}
	fmt.Printf("刷新完成：%d 个接口，耗时 %d ms，缓存 %s\n", count, elapsed.Milliseconds(), filepath.ToSlash(filepath.Join(".winc", "restful-tool", "index.json")))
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

func buildWincURI(absSlash string, line int) string {
	u := url.URL{
		Scheme: "winc",
		Host:   "file",
		Path:   "/" + strings.TrimPrefix(absSlash, "/") + ":" + strconv.Itoa(line),
	}
	return u.String()
}

func jumpTo(root, endpoint string) (string, error) {
	relPath, line, err := parseEndpoint(endpoint)
	if err != nil {
		return "", err
	}
	abs := filepath.Clean(filepath.Join(root, filepath.FromSlash(relPath)))
	if _, err := os.Stat(abs); err != nil {
		return "", fmt.Errorf("目标文件不存在：%s", abs)
	}
	uri := buildWincURI(filepath.ToSlash(abs), line)
	if err := openURI(uri); err != nil {
		return "", fmt.Errorf("调用 Winc 打开失败：%v\nURI：%s", err, uri)
	}
	return relPath, nil
}

func locate(root, endpoint string) {
	if _, err := jumpTo(root, endpoint); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func openURI(uri string) error {
	cmd := exec.Command("cmd.exe", "/c", "start", "", uri)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func main() {
	args := os.Args[1:]
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: restful-tool.exe --mode <provider|locate|refresh> <root> [query|endpoint]")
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
	default:
		fmt.Fprintf(os.Stderr, "未知模式：%s\n", mode)
		os.Exit(1)
	}
}