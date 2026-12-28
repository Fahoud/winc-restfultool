package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const maxScanFiles = 50000

type fileStamp struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime"`
}

type sourceList struct {
	Java      []fileStamp
	Poms      []fileStamp
	Truncated bool
}

func sortFileStamps(list []fileStamp) {
	sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
}

func collectSourceFiles(root string) (sourceList, error) {
	var out sourceList
	rootClean := filepath.Clean(root)
	walkErr := filepath.WalkDir(rootClean, func(p string, d fs.DirEntry, inErr error) error {
		if inErr != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p == rootClean {
				return nil
			}
			switch name {
			case "target", "build", "out", "node_modules", ".git", ".winc":
				return fs.SkipDir
			}
			if d.Type()&os.ModeSymlink != 0 {
				return fs.SkipDir
			}
			if name == "test" && filepath.Base(filepath.Dir(p)) == "src" {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		lower := strings.ToLower(name)
		isJava := strings.HasSuffix(lower, ".java")
		isPom := lower == "pom.xml"
		if !isJava && !isPom {
			return nil
		}
		if isJava && len(out.Java) >= maxScanFiles {
			out.Truncated = true
			return fs.SkipAll
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		rel, rerr := filepath.Rel(rootClean, p)
		if rerr != nil {
			return nil
		}
		st := fileStamp{Path: filepath.ToSlash(rel), Size: info.Size(), ModTime: info.ModTime().UnixNano()}
		if isPom {
			out.Poms = append(out.Poms, st)
		} else {
			out.Java = append(out.Java, st)
		}
		return nil
	})
	sortFileStamps(out.Java)
	sortFileStamps(out.Poms)
	if walkErr != nil && !errors.Is(walkErr, fs.SkipAll) {
		return out, walkErr
	}
	return out, nil
}

type javaAnnotation struct {
	Name    string
	Args    string
	HasArgs bool
	Line    int
}

type javaMethod struct {
	Name        string
	Line        int
	Annotations []javaAnnotation
}

type classMapping struct {
	HasMapping bool
	Paths      []string
	Unresolved bool
	Raw        string
}

var (
	annotationDefRe = regexp.MustCompile(`@interface\s+([A-Za-z_$][A-Za-z0-9_$]*)`)
	classDeclRe     = regexp.MustCompile(`\bclass\s+([A-Za-z_$][A-Za-z0-9_$]*)`)
	abstractModRe   = regexp.MustCompile(`\babstract\b`)
)

var (
	pomParentRe   = regexp.MustCompile(`(?s)<parent>.*?</parent>`)
	pomCommentRe  = regexp.MustCompile(`(?s)<!--.*?-->`)
	pomArtifactRe = regexp.MustCompile(`(?s)<artifactId>\s*([^<]+?)\s*</artifactId>`)
)

// literalMasker 复刻原先 maskJavaLiterals 的字符状态机：把字符串/字符字面量替换为空格。
type literalMasker struct {
	state   int // 0 code, 1 string, 2 char
	escaped bool
}

func (m *literalMasker) feed(c byte) byte {
	switch m.state {
	case 0:
		if c == '"' {
			m.state = 1
			m.escaped = false
			return ' '
		}
		if c == '\'' {
			m.state = 2
			m.escaped = false
			return ' '
		}
		return c
	case 1:
		if m.escaped {
			m.escaped = false
			return ' '
		}
		if c == '\\' {
			m.escaped = true
			return ' '
		}
		if c == '"' || c == '\n' || c == '\r' {
			m.state = 0
		}
		if c != '\n' && c != '\r' {
			return ' '
		}
		return c
	default: // state 2, char literal
		if m.escaped {
			m.escaped = false
			return ' '
		}
		if c == '\\' {
			m.escaped = true
			return ' '
		}
		if c == '\'' || c == '\n' || c == '\r' {
			m.state = 0
		}
		if c != '\n' && c != '\r' {
			return ' '
		}
		return c
	}
}

// scanJavaSource 单遍扫描源码，同时产出：
//   - code：注释替换为空格的源码（保留字符串字面量，用于提取注解参数与类名）
//   - mask：在 code 基础上把字符串/字符字面量也替换为空格（用于结构扫描）
//
// 结果与原先依次执行 stripJavaComments + maskJavaLiterals 完全一致。
func scanJavaSource(src []byte) (code, mask string) {
	codeBuf := make([]byte, len(src))
	maskBuf := make([]byte, len(src))
	var masker literalMasker
	emit := func(idx int, c byte) {
		codeBuf[idx] = c
		maskBuf[idx] = masker.feed(c)
	}
	const (
		stateCode = iota
		stateLineComment
		stateBlockComment
		stateString
		stateChar
	)
	state := stateCode
	escaped := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch state {
		case stateCode:
			if c == '/' && i+1 < len(src) && src[i+1] == '/' {
				emit(i, ' ')
				emit(i+1, ' ')
				i++
				state = stateLineComment
			} else if c == '/' && i+1 < len(src) && src[i+1] == '*' {
				emit(i, ' ')
				emit(i+1, ' ')
				i++
				state = stateBlockComment
			} else if c == '"' {
				state = stateString
				escaped = false
				emit(i, c)
			} else if c == '\'' {
				state = stateChar
				escaped = false
				emit(i, c)
			} else {
				emit(i, c)
			}
		case stateLineComment:
			if c == '\n' || c == '\r' {
				state = stateCode
				emit(i, c)
			} else {
				emit(i, ' ')
			}
		case stateBlockComment:
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				emit(i, ' ')
				emit(i+1, ' ')
				i++
				state = stateCode
			} else if c != '\n' && c != '\r' {
				emit(i, ' ')
			} else {
				emit(i, c)
			}
		case stateString:
			emit(i, c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' || c == '\n' || c == '\r' {
				state = stateCode
			}
		case stateChar:
			emit(i, c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '\'' || c == '\n' || c == '\r' {
				state = stateCode
			}
		}
	}
	return string(codeBuf), string(maskBuf)
}

func computeDepths(mask string) []int {
	depths := make([]int, len(mask)+1)
	depth := 0
	for i := 0; i < len(mask); i++ {
		depths[i] = depth
		switch mask[i] {
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		}
	}
	depths[len(mask)] = depth
	return depths
}

// computeParenDepths 记录每个位置之前尚未闭合的 '(' 数量（原 prefixStart 里逐次计算的 parenAt 数组）。
func computeParenDepths(mask string) []int {
	depths := make([]int, len(mask))
	paren := 0
	for i := 0; i < len(mask); i++ {
		depths[i] = paren
		switch mask[i] {
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		}
	}
	return depths
}

func lineStartsOf(src string) []int {
	starts := []int{0}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func lineNumberAt(starts []int, idx int) int {
	return sort.Search(len(starts), func(i int) bool { return starts[i] > idx })
}

func isIdentByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$'
}

func isSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

func matchParen(mask string, open int) int {
	depth := 0
	for i := open; i < len(mask); i++ {
		switch mask[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func matchBrace(mask string, depths []int, open int) int {
	for i := open + 1; i < len(mask); i++ {
		if mask[i] == '}' && depths[i] == depths[open]+1 {
			return i
		}
	}
	return -1
}

func simpleAnnotationName(name string) string {
	if idx := strings.LastIndex(name, "."); idx >= 0 {
		return name[idx+1:]
	}
	return name
}

func parseAnnotationAt(code, mask string, idx int, starts []int) (javaAnnotation, int, bool) {
	if idx >= len(mask) || mask[idx] != '@' {
		return javaAnnotation{}, idx, false
	}
	j := idx + 1
	for j < len(mask) && (isIdentByte(mask[j]) || mask[j] == '.') {
		j++
	}
	if j == idx+1 {
		return javaAnnotation{}, idx, false
	}
	name := simpleAnnotationName(code[idx+1 : j])
	if name == "interface" {
		return javaAnnotation{}, j, false
	}
	ann := javaAnnotation{Name: name, HasArgs: false, Line: lineNumberAt(starts, idx)}
	k := j
	for k < len(mask) && isSpaceByte(mask[k]) {
		k++
	}
	end := j
	if k < len(mask) && mask[k] == '(' {
		close := matchParen(mask, k)
		if close > k {
			ann.Args = code[k+1 : close]
			ann.HasArgs = true
			end = close + 1
		}
	}
	return ann, end, true
}

func extractAnnotations(code, mask string, start, end int, starts []int) []javaAnnotation {
	var out []javaAnnotation
	for i := start; i < end && i < len(mask); {
		if mask[i] != '@' {
			i++
			continue
		}
		ann, next, ok := parseAnnotationAt(code, mask, i, starts)
		if !ok {
			i++
			continue
		}
		if next <= i {
			i++
			continue
		}
		out = append(out, ann)
		i = next
	}
	return out
}

func prefixStart(mask string, depths, parenDepths []int, idx int) int {
	for i := idx - 1; i >= 0; i-- {
		// Ignore tokens inside parentheses (e.g. annotation arguments like
		// @RequestMapping({ "/a" }) whose closing brace is at depth 0 again).
		if i < len(parenDepths) && parenDepths[i] != 0 {
			continue
		}
		if mask[i] == ';' && depths[i] == 0 {
			return i + 1
		}
		if mask[i] == '}' && depths[i+1] == 0 {
			return i + 1
		}
	}
	return 0
}

func splitTopLevel(text string, sep byte) []string {
	var parts []string
	start := 0
	depthParen, depthBrace, depthBracket := 0, 0, 0
	var quote byte
	escaped := false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quote != 0 {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '(':
			depthParen++
		case ')':
			if depthParen > 0 {
				depthParen--
			}
		case '{':
			depthBrace++
		case '}':
			if depthBrace > 0 {
				depthBrace--
			}
		case '[':
			depthBracket++
		case ']':
			if depthBracket > 0 {
				depthBracket--
			}
		default:
			if c == sep && depthParen == 0 && depthBrace == 0 && depthBracket == 0 {
				parts = append(parts, text[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, text[start:])
	return parts
}

func topLevelEqualsIndex(text string) int {
	depthParen, depthBrace, depthBracket := 0, 0, 0
	var quote byte
	escaped := false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quote != 0 {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '(':
			depthParen++
		case ')':
			if depthParen > 0 {
				depthParen--
			}
		case '{':
			depthBrace++
		case '}':
			if depthBrace > 0 {
				depthBrace--
			}
		case '[':
			depthBracket++
		case ']':
			if depthBracket > 0 {
				depthBracket--
			}
		default:
			if c == '=' && depthParen == 0 && depthBrace == 0 && depthBracket == 0 {
				return i
			}
		}
	}
	return -1
}

func parseAnnotationArgs(args string) (positional []string, named map[string]string) {
	named = map[string]string{}
	for _, seg := range splitTopLevel(args, ',') {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		if eq := topLevelEqualsIndex(seg); eq >= 0 {
			key := strings.TrimSpace(seg[:eq])
			val := strings.TrimSpace(seg[eq+1:])
			named[key] = val
		} else {
			positional = append(positional, seg)
		}
	}
	return positional, named
}

func unquoteJavaString(expr string) (string, bool) {
	expr = strings.TrimSpace(expr)
	if len(expr) < 2 || expr[0] != '"' || expr[len(expr)-1] != '"' {
		return "", false
	}
	inner := expr[1 : len(expr)-1]
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if c == '"' {
			return "", false
		}
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		i++
		if i >= len(inner) {
			return "", false
		}
		switch inner[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case '\\', '"', '\'':
			b.WriteByte(inner[i])
		case 'u':
			if i+4 >= len(inner) {
				return "", false
			}
			var val rune
			for k := 0; k < 4; k++ {
				d := inner[i+1+k]
				val <<= 4
				switch {
				case d >= '0' && d <= '9':
					val |= rune(d - '0')
				case d >= 'a' && d <= 'f':
					val |= rune(d-'a') + 10
				case d >= 'A' && d <= 'F':
					val |= rune(d-'A') + 10
				default:
					return "", false
				}
			}
			b.WriteRune(val)
			i += 4
		default:
			b.WriteByte(inner[i])
		}
	}
	return b.String(), true
}

func resolveStringValues(expr string) ([]string, bool) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, false
	}
	var items []string
	if strings.HasPrefix(expr, "{") && strings.HasSuffix(expr, "}") {
		items = splitTopLevel(expr[1:len(expr)-1], ',')
	} else {
		items = []string{expr}
	}
	var values []string
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		val, ok := unquoteJavaString(item)
		if !ok {
			return nil, false
		}
		values = append(values, val)
	}
	if len(values) == 0 {
		return []string{""}, true
	}
	return values, true
}

func resolveRequestMethods(expr string) ([]string, bool) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, false
	}
	var items []string
	if strings.HasPrefix(expr, "{") && strings.HasSuffix(expr, "}") {
		items = splitTopLevel(expr[1:len(expr)-1], ',')
	} else {
		items = []string{expr}
	}
	valid := map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "HEAD": true, "OPTIONS": true, "TRACE": true}
	var methods []string
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if idx := strings.LastIndex(item, "."); idx >= 0 {
			item = item[idx+1:]
		}
		item = strings.ToUpper(strings.TrimSpace(item))
		if !valid[item] {
			return nil, false
		}
		methods = append(methods, item)
	}
	if len(methods) == 0 {
		return nil, false
	}
	return methods, true
}

func parseMappingAnnotation(ann javaAnnotation) (paths []string, unresolved bool, rawPath string, methods []string) {
	switch ann.Name {
	case "GetMapping":
		methods = []string{"GET"}
	case "PostMapping":
		methods = []string{"POST"}
	case "PutMapping":
		methods = []string{"PUT"}
	case "DeleteMapping":
		methods = []string{"DELETE"}
	case "PatchMapping":
		methods = []string{"PATCH"}
	case "RequestMapping":
		methods = nil
	default:
		return nil, false, "", nil
	}
	args := ""
	if ann.HasArgs {
		args = ann.Args
	}
	positional, named := parseAnnotationArgs(args)
	var pathExprs []string
	if value, ok := named["value"]; ok {
		pathExprs = append(pathExprs, value)
	}
	if value, ok := named["path"]; ok {
		pathExprs = append(pathExprs, value)
	}
	if len(pathExprs) == 0 && len(positional) > 0 {
		pathExprs = append(pathExprs, positional[0])
	}
	if len(pathExprs) == 0 {
		paths = []string{""}
	} else {
		for _, expr := range pathExprs {
			vals, ok := resolveStringValues(expr)
			if !ok {
				return nil, true, expr, methods
			}
			paths = append(paths, vals...)
		}
	}
	if ann.Name == "RequestMapping" {
		if methodExpr, ok := named["method"]; ok {
			if parsed, ok := resolveRequestMethods(methodExpr); ok {
				methods = parsed
			}
		}
	}
	return paths, false, "", methods
}

func isMappingAnnotation(name string) bool {
	switch name {
	case "RequestMapping", "GetMapping", "PostMapping", "PutMapping", "DeleteMapping", "PatchMapping":
		return true
	}
	return false
}

func joinApiPath(classPath, methodPath string) string {
	var segments []string
	add := func(raw string) {
		for _, seg := range strings.Split(raw, "/") {
			if seg != "" {
				segments = append(segments, seg)
			}
		}
	}
	add(classPath)
	add(methodPath)
	if len(segments) == 0 {
		return "/"
	}
	return "/" + strings.Join(segments, "/")
}

func parsePomArtifactID(pomFilePath string) string {
	data, err := os.ReadFile(pomFilePath)
	if err != nil {
		return ""
	}
	text := string(data)
	text = pomCommentRe.ReplaceAllString(text, "")
	text = pomParentRe.ReplaceAllString(text, "")
	if m := pomArtifactRe.FindStringSubmatch(text); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// resolveModule 用扫描阶段收集到的 pom 目录表计算文件所属模块名，语义与原 moduleResolver 一致：
// 就近 pom.xml 的 artifactId，为空则用相对目录；找不到 pom 则取顶层目录名。
func resolveModule(relSlash string, pomDirs map[string]string) string {
	origDir := path.Dir(filepath.ToSlash(relSlash))
	dir := origDir
	for {
		if artifact, ok := pomDirs[dir]; ok {
			if artifact != "" {
				return artifact
			}
			if dir == "." || dir == "/" || dir == "" {
				return "(root)"
			}
			return dir
		}
		if dir == "." || dir == "/" || dir == "" {
			break
		}
		parent := path.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if origDir == "." || origDir == "/" || origDir == "" {
		return "(root)"
	}
	first := strings.Split(origDir, "/")[0]
	if first == "" || first == "." {
		return "(root)"
	}
	return first
}

func parseControllerMethods(code, mask string, starts, depths []int, bodyStart, bodyEnd int) []javaMethod {
	var methods []javaMethod
	var pending []javaAnnotation
	i := bodyStart
memberLoop:
	for i < bodyEnd {
		for i < bodyEnd && (isSpaceByte(mask[i]) || depths[i] != 1) {
			i++
		}
		if i >= bodyEnd {
			break
		}
		if mask[i] == '@' {
			ann, next, ok := parseAnnotationAt(code, mask, i, starts)
			if ok && next > i {
				pending = append(pending, ann)
				i = next
				continue
			}
			if strings.HasPrefix(mask[i:], "@interface") {
				// nested annotation type: skip its body
				if open := strings.IndexByte(mask[i:], '{'); open >= 0 {
					open += i
					if close := matchBrace(mask, depths, open); close > open {
						i = close + 1
						pending = nil
						continue
					}
				}
			}
			i++
			continue
		}
		// Nested types are not included in the endpoint list.
		if isWordAt(mask, i, "class") || isWordAt(mask, i, "interface") || isWordAt(mask, i, "enum") || isWordAt(mask, i, "record") {
			if open := strings.IndexByte(mask[i:], '{'); open >= 0 {
				open += i
				if close := matchBrace(mask, depths, open); close > open {
					i = close + 1
				} else {
					i = open + 1
				}
			} else {
				i++
			}
			pending = nil
			continue
		}
		hasEquals := false
		methodName := ""
		methodNameIdx := -1
		for j := i; j < bodyEnd; j++ {
			if depths[j] != 1 {
				continue
			}
			ch := mask[j]
			if isSpaceByte(ch) {
				continue
			}
			if ch == '@' {
				ann, next, ok := parseAnnotationAt(code, mask, j, starts)
				if ok && next > j {
					pending = append(pending, ann)
					j = next - 1
				}
				continue
			}
			if ch == '=' {
				hasEquals = true
				continue
			}
			if ch == ';' {
				pending = nil
				i = j + 1
				continue memberLoop
			}
			if ch == '{' {
				if close := matchBrace(mask, depths, j); close > j {
					i = close + 1
				} else {
					i = j + 1
				}
				pending = nil
				continue memberLoop
			}
			if ch == '}' {
				i = bodyEnd
				continue memberLoop
			}
			if ch == '(' {
				if hasEquals {
					if close := matchParen(mask, j); close > j {
						j = close
					}
					continue
				}
				k := j - 1
				for k >= i && isSpaceByte(mask[k]) {
					k--
				}
				endK := k
				for k >= i && isIdentByte(mask[k]) {
					k--
				}
				if endK > k {
					methodName = mask[k+1 : endK+1]
					methodNameIdx = k + 1
				}
				closeParen := matchParen(mask, j)
				if closeParen < 0 {
					i = j + 1
					continue memberLoop
				}
				j = closeParen
				for m := j + 1; m < bodyEnd; m++ {
					if depths[m] != 1 {
						continue
					}
					if mask[m] == '{' {
						if methodName != "" {
							methods = append(methods, javaMethod{Name: methodName, Line: lineNumberAt(starts, methodNameIdx), Annotations: pending})
						}
						if closeBody := matchBrace(mask, depths, m); closeBody > m {
							i = closeBody + 1
						} else {
							i = m + 1
						}
						pending = nil
						continue memberLoop
					}
					if mask[m] == ';' {
						pending = nil
						i = m + 1
						continue memberLoop
					}
				}
				pending = nil
				i = bodyEnd
				continue memberLoop
			}
			if ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch == '_' || ch == '$' {
				wordEnd := j
				for wordEnd < bodyEnd && isIdentByte(mask[wordEnd]) {
					wordEnd++
				}
				word := mask[j:wordEnd]
				if (word == "class" || word == "interface" || word == "enum" || word == "record") && (j == 0 || mask[j-1] != '.') {
					if open := strings.IndexByte(mask[wordEnd:], '{'); open >= 0 {
						open += wordEnd
						if close := matchBrace(mask, depths, open); close > open {
							i = close + 1
						} else {
							i = open + 1
						}
					} else {
						i = wordEnd
					}
					pending = nil
					continue memberLoop
				}
				j = wordEnd - 1
				continue
			}
		}
		i = bodyEnd
	}
	return methods
}

func isWordAt(mask string, idx int, word string) bool {
	if idx+len(word) > len(mask) || mask[idx:idx+len(word)] != word {
		return false
	}
	if idx > 0 && mask[idx-1] == '.' {
		return false
	}
	if idx+len(word) < len(mask) && isIdentByte(mask[idx+len(word)]) {
		return false
	}
	return idx == 0 || !isIdentByte(mask[idx-1])
}

// parseMetaDefsFromData 从单个源文件中提取 `@interface` 注解定义及其父注解，
// 用于推导项目内的 Controller 组合元注解集合。
func parseMetaDefsFromData(data []byte) map[string][]string {
	if !bytes.Contains(data, []byte("@interface")) {
		return nil
	}
	code, mask := scanJavaSource(data)
	starts := lineStartsOf(code)
	depths := computeDepths(mask)
	parenDepths := computeParenDepths(mask)
	var defs map[string][]string
	for _, loc := range annotationDefRe.FindAllStringSubmatchIndex(mask, -1) {
		name := mask[loc[2]:loc[3]]
		start := prefixStart(mask, depths, parenDepths, loc[0])
		for _, ann := range extractAnnotations(code, mask, start, loc[0], starts) {
			if defs == nil {
				defs = map[string][]string{}
			}
			defs[name] = append(defs[name], ann.Name)
		}
	}
	return defs
}

// parseControllerFile 解析单个已通过预筛的源文件，产出其全部接口条目。
// 解析与排序规则与原 scanWorkspace 内的循环完全一致。
func parseControllerFile(relSlash, module string, data []byte, controllerAnnotations map[string]bool) []Entry {
	code, mask := scanJavaSource(data)
	starts := lineStartsOf(code)
	depths := computeDepths(mask)
	parenDepths := computeParenDepths(mask)
	var entries []Entry
	for _, loc := range classDeclRe.FindAllStringSubmatchIndex(mask, -1) {
		classKw := loc[0]
		if depths[classKw] != 0 {
			continue
		}
		className := mask[loc[2]:loc[3]]
		prefixStartIdx := prefixStart(mask, depths, parenDepths, classKw)
		prefix := mask[prefixStartIdx:classKw]
		if abstractModRe.MatchString(prefix) {
			continue
		}
		isController := false
		classMapping := classMapping{Paths: []string{""}}
		for _, ann := range extractAnnotations(code, mask, prefixStartIdx, classKw, starts) {
			if controllerAnnotations[ann.Name] {
				isController = true
			}
			if ann.Name == "RequestMapping" {
				paths, unresolved, raw, _ := parseMappingAnnotation(ann)
				classMapping.HasMapping = true
				classMapping.Paths = paths
				classMapping.Unresolved = unresolved
				classMapping.Raw = raw
			}
		}
		if !isController {
			continue
		}
		openBrace := -1
		for i := loc[1]; i < len(mask); i++ {
			if mask[i] == ';' {
				break
			}
			if mask[i] == '{' {
				openBrace = i
				break
			}
		}
		if openBrace < 0 {
			continue
		}
		closeBrace := matchBrace(mask, depths, openBrace)
		if closeBrace <= openBrace {
			continue
		}
		methods := parseControllerMethods(code, mask, starts, depths, openBrace+1, closeBrace)
		for _, method := range methods {
			var mappingAnns []javaAnnotation
			for _, ann := range method.Annotations {
				if isMappingAnnotation(ann.Name) {
					mappingAnns = append(mappingAnns, ann)
				}
			}
			if len(mappingAnns) == 0 {
				continue
			}
			line := method.Line
			value := fmt.Sprintf("%s:%d", relSlash, line)
			controllerMethod := className + "#" + method.Name
			for _, ann := range mappingAnns {
				paths, unresolved, rawPath, httpMethods := parseMappingAnnotation(ann)
				if len(httpMethods) == 0 {
					httpMethods = []string{"ANY"}
				}
				if classMapping.Unresolved || unresolved {
					raw := rawPath
					if !unresolved && classMapping.Unresolved {
						raw = classMapping.Raw + rawPath
					}
					if raw == "" {
						raw = "常量/拼接路径"
					}
					for _, httpMethod := range httpMethods {
						entries = append(entries, Entry{
							Value:      value,
							Method:     httpMethod,
							Path:       raw,
							Module:     module,
							Controller: controllerMethod,
							Unresolved: true,
						})
					}
					continue
				}
				for _, classPath := range classMapping.Paths {
					for _, methodPath := range paths {
						fullPath := joinApiPath(classPath, methodPath)
						for _, httpMethod := range httpMethods {
							entries = append(entries, Entry{
								Value:      value,
								Method:     httpMethod,
								Path:       fullPath,
								Module:     module,
								Controller: controllerMethod,
							})
						}
					}
				}
			}
		}
	}
	return entries
}
