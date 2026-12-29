package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// --- 测试用最小工作区 fixture ---

const fixturePomRoot = `<project><artifactId>demo-root</artifactId></project>`
const fixturePomUser = `<project><artifactId>demo-user</artifactId></project>`

const fixtureMeta = `package demo.anno;

import java.lang.annotation.*;

@Target(ElementType.TYPE)
@Retention(RetentionPolicy.RUNTIME)
@RestController
@RequestMapping("/api")
public @interface ApiEndpoint {
}`

const fixtureController = `package demo.user;

import org.springframework.web.bind.annotation.*;

@RestController
@RequestMapping("/users")
public class UserController {

    // GET /users/{id}
    @GetMapping("/{id}")
    public String get(@PathVariable long id) { return "ok"; }

    @RequestMapping(value = "/save", method = {RequestMethod.POST, RequestMethod.PUT})
    public String save() { return "ok"; }

    @PostMapping("/export")
    public String export() { return "ok"; }
}`

const fixturePlain = `package demo.other;

public class PlainService {
    public String work() { return "ok"; }
}`

const fixtureUnresolved = `package demo.user;

@RestController
public class ConstantPathController {
    @GetMapping(Constants.PREFIX + "/detail")
    public String detail() { return "ok"; }
}`

const fixtureCustomController = `package demo.user;

import demo.anno.ApiEndpoint;

@ApiEndpoint
public class ReportController {
    @GetMapping("/detail")
    public String detail() { return "ok"; }
}`

func writeFixture(t *testing.T, root string) {
	t.Helper()
	mustWrite := func(rel, content string) {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("pom.xml", fixturePomRoot)
	mustWrite("demo-user/pom.xml", fixturePomUser)
	mustWrite("src/main/java/demo/anno/ApiEndpoint.java", fixtureMeta)
	mustWrite("demo-user/src/main/java/demo/user/UserController.java", fixtureController)
	mustWrite("demo-user/src/main/java/demo/other/PlainService.java", fixturePlain)
	mustWrite("demo-user/src/main/java/demo/user/ConstantPathController.java", fixtureUnresolved)
	mustWrite("demo-user/src/main/java/demo/user/ReportController.java", fixtureCustomController)
	mustWrite("demo-user/src/test/java/demo/user/UserControllerTest.java", `package ignored; public class UserControllerTest {}`)
}

func buildFull(t *testing.T, root string) *scanResult {
	t.Helper()
	res, err := buildIndex(context.Background(), root, nil, true)
	if err != nil {
		t.Fatalf("全量构建失败: %v", err)
	}
	return res
}

func entriesOf(res *scanResult) []Entry {
	return res.Entries
}

func findEntry(entries []Entry, method, path string) *Entry {
	for i := range entries {
		if entries[i].Method == method && entries[i].Path == path {
			return &entries[i]
		}
	}
	return nil
}

// --- 解析器回归 ---

func TestParseControllerBasics(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root)
	res := buildFull(t, root)
	entries := entriesOf(res)

	if got := len(entries); got != 6 {
		t.Fatalf("期望 6 个接口，得到 %d: %+v", got, entries)
	}
	if e := findEntry(entries, "GET", "/users/{id}"); e == nil {
		t.Fatalf("缺少 GET /users/{id}: %+v", entries)
	} else if e.Controller != "UserController#get" {
		t.Fatalf("Controller 方法名错误: %s", e.Controller)
	} else if e.Module != "demo-user" {
		t.Fatalf("模块名错误: %s", e.Module)
	} else if !strings.HasSuffix(e.Value, "UserController.java:11") {
		t.Fatalf("定位值错误: %s", e.Value)
	}
	if e := findEntry(entries, "POST", "/users/save"); e == nil {
		t.Fatalf("缺少 POST /users/save: %+v", entries)
	}
	if e := findEntry(entries, "PUT", "/users/save"); e == nil {
		t.Fatalf("缺少 PUT /users/save（RequestMethod 数组）: %+v", entries)
	}
	if e := findEntry(entries, "POST", "/users/export"); e == nil {
		t.Fatalf("缺少 POST /users/export: %+v", entries)
	}
	if res.Cache.Stats.Unresolved != 1 {
		t.Fatalf("期望 1 个未解析路径，得到 %d", res.Cache.Stats.Unresolved)
	}
	if res.Cache.Stats.JavaFiles != 5 {
		t.Fatalf("Java 文件计数错误: %d", res.Cache.Stats.JavaFiles)
	}
	if findEntry(entries, "GET", "/test/anything") != nil {
		t.Fatal("src/test 目录不应被扫描")
	}
}

func TestCustomMetaAnnotationClosure(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root)
	res := buildFull(t, root)
	// ApiEndpoint 是 @RestController 元注解，ReportController 使用它，应被识别为 Controller。
	// 与旧版一致：元注解只影响「是否 Controller」，其 @RequestMapping("/api") 参数不参与路径合并。
	if e := findEntry(entriesOf(res), "GET", "/detail"); e == nil {
		t.Fatalf("自定义元注解 @ApiEndpoint 未生效: %+v", res.Entries)
	} else if e.Controller != "ReportController#detail" || e.Module != "demo-user" {
		t.Fatalf("自定义元注解接口信息错误: %+v", e)
	}
	names := res.Cache.ControllerAnnotations
	sort.Strings(names)
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "ApiEndpoint") {
		t.Fatalf("缓存缺少 ApiEndpoint: %v", names)
	}
}

func TestZeroByteAndEmptyFiles(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root)
	// 空文件与其他文件混在一起，必须产出正常（无接口）记录而不是破坏索引。
	abs := filepath.Join(root, "demo-user/src/main/java/demo/Empty.java")
	if err := os.WriteFile(abs, []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	res := buildFull(t, root)
	for _, rec := range res.Cache.Files {
		if rec.Path == "" {
			t.Fatalf("缓存中出现空路径记录: %+v", res.Cache.Files)
		}
	}
	if res.Cache.Stats.JavaFiles != 6 {
		t.Fatalf("Java 文件计数错误: %d", res.Cache.Stats.JavaFiles)
	}
}

// --- 增量 vs 全量一致性 ---

func assertSameEntries(t *testing.T, a, b []Entry, phase string) {
	t.Helper()
	if len(a) != len(b) {
		t.Fatalf("%s: 接口数不一致 全量=%d 增量=%d", phase, len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("%s: 第 %d 个接口不一致\n全量: %+v\n增量: %+v", phase, i, a[i], b[i])
		}
	}
}

func writeCacheFrom(t *testing.T, root string, res *scanResult) {
	t.Helper()
	res.Cache.Stats.DurationMs = res.Duration.Milliseconds()
	if err := writeCache(root, res.Cache); err != nil {
		t.Fatal(err)
	}
}

func incrementalBuild(t *testing.T, root string) *scanResult {
	t.Helper()
	res, err := rebuildCacheForTest(root)
	if err != nil {
		t.Fatalf("增量构建失败: %v", err)
	}
	if res == nil {
		t.Fatal("增量构建返回空结果")
	}
	// 与生产流程一致：每次增量后写回缓存，供下一次差量对比。
	writeCacheFrom(t, root, res)
	return res
}

func TestIncrementalAddModifyDelete(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root)
	full1 := buildFull(t, root)
	writeCacheFrom(t, root, full1)

	// 无变化：增量结果应与全量一致，且无重解析。
	noChange := incrementalBuild(t, root)
	assertSameEntries(t, entriesOf(full1), entriesOf(noChange), "无变化")
	if noChange.Parsed != 0 || noChange.Changed != 0 {
		t.Fatalf("无变化时不应有解析/变化文件: parsed=%d changed=%d", noChange.Parsed, noChange.Changed)
	}

	// 新增 Controller。
	abs := filepath.Join(root, "demo-user/src/main/java/demo/user/OrderController.java")
	if err := os.WriteFile(abs, []byte(strings.ReplaceAll(fixtureController, "UserController", "OrderController")), 0o644); err != nil {
		t.Fatal(err)
	}
	added := incrementalBuild(t, root)
	if added.Changed != 1 || added.Parsed != 1 {
		t.Fatalf("新增 1 个文件应只解析 1 个: changed=%d parsed=%d", added.Changed, added.Parsed)
	}
	if e := findEntry(entriesOf(added), "GET", "/users/{id}"); e == nil || e.Module != "demo-user" {
		t.Fatalf("新增 Controller 接口缺失: %+v", entriesOf(added))
	}
	assertSameEntries(t, entriesOf(buildFull(t, root)), entriesOf(added), "新增")

	// 修改方法路径。
	abs = filepath.Join(root, "demo-user/src/main/java/demo/user/UserController.java")
	newSrc := strings.ReplaceAll(fixtureController, `@GetMapping("/{id}")`, `@GetMapping("/{userId}/info")`)
	if err := os.WriteFile(abs, []byte(newSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	modified := incrementalBuild(t, root)
	if modified.Parsed != 1 {
		t.Fatalf("修改 1 个文件应只解析 1 个: changed=%d parsed=%d", modified.Changed, modified.Parsed)
	}
	if findEntry(entriesOf(modified), "GET", "/users/{userId}/info") == nil {
		t.Fatalf("修改后的路径未生效: %+v", entriesOf(modified))
	}
	// OrderController 是原 UserController 的副本，仍合法拥有 /users/{id}；
	// 需要断言的是 UserController.java 不再产出旧路径。
	for _, e := range entriesOf(modified) {
		if strings.Contains(e.Value, "UserController.java") && e.Path == "/users/{id}" {
			t.Fatalf("UserController 的旧路径应已被替换: %+v", e)
		}
	}
	assertSameEntries(t, entriesOf(buildFull(t, root)), entriesOf(modified), "修改")

	// 删除文件。
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}
	deleted := incrementalBuild(t, root)
	for _, e := range entriesOf(deleted) {
		if strings.Contains(e.Value, "UserController.java") {
			t.Fatalf("删除文件后其接口应消失: %+v", e)
		}
	}
	if findEntry(entriesOf(deleted), "GET", "/detail") == nil {
		t.Fatal("其他 Controller 的接口不应受删除影响")
	}
	if deleted.Changed < 1 {
		t.Fatalf("删除文件应计入变化数: changed=%d", deleted.Changed)
	}
	assertSameEntries(t, entriesOf(buildFull(t, root)), entriesOf(deleted), "删除")
}

func TestIncrementalPomChangeOnlyRemapsModules(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root)
	full1 := buildFull(t, root)
	writeCacheFrom(t, root, full1)

	// 修改子模块 artifactId。
	if err := os.WriteFile(filepath.Join(root, "demo-user/pom.xml"),
		[]byte(`<project><artifactId>demo-user-renamed</artifactId></project>`), 0o644); err != nil {
		t.Fatal(err)
	}
	inc := incrementalBuild(t, root)
	if inc.Parsed != 0 {
		t.Fatalf("仅 pom 变化不应重解析 Java: parsed=%d", inc.Parsed)
	}
	for _, e := range entriesOf(inc) {
		if strings.Contains(e.Value, "UserController.java") && e.Module != "demo-user-renamed" {
			t.Fatalf("模块名未更新: %+v", e)
		}
	}
	fullNow := buildFull(t, root)
	assertSameEntries(t, entriesOf(fullNow), entriesOf(inc), "pom 变化")
}

func TestIncrementalMetaDefChangeTriggersFullParse(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root)
	full1 := buildFull(t, root)
	writeCacheFrom(t, root, full1)

	// 去掉 ApiEndpoint 上的 @RestController → 它不再是 Controller 元注解。
	changed := strings.ReplaceAll(fixtureMeta, "@RestController\n", "")
	if err := os.WriteFile(filepath.Join(root, "src/main/java/demo/anno/ApiEndpoint.java"), []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	inc := incrementalBuild(t, root)
	if !inc.Full {
		t.Fatal("元注解集合变化应升级为全量重解析")
	}
	fullNow := buildFull(t, root)
	assertSameEntries(t, entriesOf(fullNow), entriesOf(inc), "元注解变化")
}

func TestCacheVersionMismatchRebuilds(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root)
	full1 := buildFull(t, root)
	writeCacheFrom(t, root, full1)
	// 写入一个版本号不符的缓存。
	bad := *full1.Cache
	bad.Version = 3
	data, _ := json.Marshal(&bad)
	if err := os.WriteFile(cachePath(root), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCache(root); err == nil {
		t.Fatal("版本不符应返回错误")
	}
	// rebuildCache(check) 应退化为全量并成功。
	if _, err := rebuildCacheForTest(root); err != nil {
		t.Fatalf("版本不符时重建失败: %v", err)
	}
}

func rebuildCacheForTest(root string) (*scanResult, error) {
	cache, _ := loadCacheWithRetry(root)
	full := cache == nil
	return buildIndex(context.Background(), root, cache, full)
}

// --- 搜索与排序 ---

func TestFilterEntriesOrdering(t *testing.T) {
	entries := []Entry{
		{Value: "a", Method: "GET", Path: "/api/users/{id}", Module: "m"},
		{Value: "b", Method: "POST", Path: "/api/users/{id}/batch", Module: "m"},
		{Value: "c", Method: "GET", Path: "/uid/report", Module: "m"},
	}
	got := filterEntries(entries, "uid")
	if len(got) != 3 {
		t.Fatalf("子序列匹配应命中 3 项，得到 %d: %+v", len(got), got)
	}
	// 连续命中（/uid/report）排在子序列命中之前。
	if got[0].Value != "c" {
		t.Fatalf("连续匹配应排在子序列之前: %+v", got)
	}
	got2 := filterEntries(entries, "id api")
	if len(got2) != 2 {
		t.Fatalf("多关键字应命中 a/b 两项: %+v", got2)
	}
	names := ""
	for _, e := range got2 {
		names += e.Value
	}
	if !strings.Contains(names, "a") || !strings.Contains(names, "b") {
		t.Fatalf("多关键字应同时包含 a 与 b: %+v", got2)
	}
}

func TestUnresolvedExcludedFromKeywordSearch(t *testing.T) {
	entries := []Entry{
		{Value: "a", Method: "GET", Path: "常量/拼接路径", Unresolved: true},
	}
	got := filterEntries(entries, "path")
	if len(got) != 0 {
		t.Fatalf("未解析路径不应参与关键字搜索: %+v", got)
	}
	all := filterEntries(entries, "")
	if len(all) != 1 {
		t.Fatalf("空查询应包含未解析项: %+v", all)
	}
}

func TestMaxCandidates(t *testing.T) {
	var entries []Entry
	for i := 0; i < maxCandidates+100; i++ {
		entries = append(entries, Entry{Value: fmt.Sprintf("v%d", i), Method: "GET", Path: "/x", Module: "m"})
	}
	if got := len(filterEntries(entries, "")); got != maxCandidates {
		t.Fatalf("候选上限错误: %d", got)
	}
}

// --- 输出格式 ---

func TestEntryLabelFormat(t *testing.T) {
	e := Entry{Method: "GET", Path: "/api/users/{id}", Module: "m", Controller: "UserController#get", Value: "a/b.java:1"}
	if entryLabel(e) != "GET /api/users/{id}" {
		t.Fatalf("provider label 格式错误: %q", entryLabel(e))
	}
	// provider：未解析标记在方法名之后，与旧版逐字节一致。
	e.Unresolved = true
	e.Path = "常量路径"
	want := "GET [路径未解析] 常量路径"
	if got := entryLabel(e); got != want {
		t.Fatalf("provider 未解析 label 格式错误: %q != %q", got, want)
	}
	// discover：未解析标记在最前面，并附带模块/Controller/value 后缀。
	wantDiscover := "[路径未解析] GET 常量路径 · m · UserController#get · a/b.java:1"
	if got := discoverLabel(e); got != wantDiscover {
		t.Fatalf("discover 未解析 label 格式错误: %q != %q", got, wantDiscover)
	}
	e.Unresolved = false
	e.Path = "/api/users/{id}"
	wantDiscover = "GET /api/users/{id} · m · UserController#get · a/b.java:1"
	if got := discoverLabel(e); got != wantDiscover {
		t.Fatalf("discover label 格式错误: %q != %q", got, wantDiscover)
	}
}

func TestScanJavaSourceEquivalence(t *testing.T) {
	cases := []string{
		`package a; /* 块注释 */ class A {}`,
		`package a; class B { String s = "//not comment"; char c = '"'; }`,
		"package a; class C { // 行注释\nString s = \"\\\"\"; }",
		`package a; class D { int x = 1/2; }`,
		`''`, `""`, `"\\"`, `"unclosed`, `'a'`, `/**/`, `//`,
	}
	for _, src := range cases {
		code, mask := scanJavaSource([]byte(src))
		if len(code) != len(src) || len(mask) != len(src) {
			t.Fatalf("长度必须保持不变: %q", src)
		}
		// 注释必须被空格替换，且换行数不变。
		if strings.Count(code, "\n") != strings.Count(src, "\n") {
			t.Fatalf("换行数必须保持不变: %q -> %q", src, code)
		}
	}
}

// --- 安全回归 ---

func TestBuildWincURIEscapesShellMetaChars(t *testing.T) {
	uri := buildWincURI("D:/proj/R&D/a&calc&/(x);'$.java", 12)
	for _, ch := range []string{"&", ";", "(", ")", "'"} {
		if strings.Contains(uri, ch) {
			t.Fatalf("URI 不应保留原始 shell 元字符 %q: %s", ch, uri)
		}
	}
	if !strings.HasPrefix(uri, "winc://file/") || !strings.HasSuffix(uri, ":12") {
		t.Fatalf("URI 结构错误: %s", uri)
	}
	if strings.Contains(uri, "%3A") {
		t.Fatalf("路径分隔与行号冒号不应被编码: %s", uri)
	}
	if !strings.Contains(uri, "R%26D") {
		t.Fatalf("& 应编码为 %%26: %s", uri)
	}
	// 普通中文/空格路径仍应可读编码。
	plain := buildWincURI("D:/proj/中文 目录/A.java", 3)
	if !strings.HasSuffix(plain, ":3") || strings.Contains(plain, " ") {
		t.Fatalf("中文/空格路径编码异常: %s", plain)
	}
}

func TestEndpointPathConfinement(t *testing.T) {
	root := t.TempDir()
	valid := []string{"demo-user/src/main/java/demo/user/UserController.java", "A.JAVA"}
	for _, rel := range valid {
		if _, _, err := resolveEndpointPath(root, rel); err != nil {
			t.Fatalf("合法相对路径被拒绝 %q: %v", rel, err)
		}
	}
	bad := []string{
		`..\..\Windows\win.ini`,
		`..\evil.java`,
		`a/../../b.java`,
		`C:\evil.java`,
		`\evil.java`,
		`/etc/passwd`,
		`evil.txt`,
		`..`,
		``,
	}
	for _, rel := range bad {
		if _, _, err := resolveEndpointPath(root, rel); err == nil {
			t.Fatalf("非法路径未被拒绝: %q", rel)
		}
	}
	if _, err := jumpTo(root, `..\..\Windows\win.ini:1`); err == nil {
		t.Fatal("jumpTo 不应接受越界路径")
	}
}

func TestLoadCacheRejectsForgedEntries(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root)
	full1 := buildFull(t, root)
	writeCacheFrom(t, root, full1)
	if _, err := loadCache(root); err != nil {
		t.Fatalf("扫描器自产缓存应通过校验: %v", err)
	}

	forge := func(mutate func(*cacheFile)) error {
		c := *full1.Cache
		c.Files = append([]fileRecord(nil), full1.Cache.Files...)
		c.Files[0].Entries = append([]Entry(nil), full1.Cache.Files[0].Entries...)
		mutate(&c)
		data, _ := json.Marshal(&c)
		if err := os.WriteFile(cachePath(root), data, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := loadCache(root)
		return err
	}

	if err := forge(func(c *cacheFile) {
		c.Files[0].Path = "../escape.java"
	}); !isCacheContentError(err) {
		t.Fatalf("越界文件路径应判为缓存内容错误: %v", err)
	}
	if err := forge(func(c *cacheFile) {
		for fi := range c.Files {
			if len(c.Files[fi].Entries) > 0 {
				c.Files[fi].Entries[0].Value = `..\..\evil.java:1`
				return
			}
		}
		t.Fatal("fixture 缺少条目")
	}); !isCacheContentError(err) {
		t.Fatalf("越界定位值应判为缓存内容错误: %v", err)
	}
	if err := forge(func(c *cacheFile) {
		for fi := range c.Files {
			if len(c.Files[fi].Entries) > 0 {
				c.Files[fi].Entries[0].Value = `a.txt:1`
				return
			}
		}
	}); !isCacheContentError(err) {
		t.Fatalf("非 .java 定位值应判为缓存内容错误: %v", err)
	}
	if err := forge(func(c *cacheFile) {
		for fi := range c.Files {
			if len(c.Files[fi].Entries) > 0 {
				c.Files[fi].Entries[0].Method = "GET & calc"
				return
			}
		}
	}); !isCacheContentError(err) {
		t.Fatalf("非法 HTTP 方法应判为缓存内容错误: %v", err)
	}
}

func TestShouldTriggerCheckRejectsFutureState(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root)
	if err := os.MkdirAll(cacheDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	state := refreshState{LastCheckedAtUnixNano: time.Now().Add(time.Hour).UnixNano()}
	data, _ := json.Marshal(state)
	if err := os.WriteFile(statePath(root), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if !shouldTriggerCheck(root) {
		t.Fatal("未来时间戳应视为陈旧并触发校验")
	}
}
