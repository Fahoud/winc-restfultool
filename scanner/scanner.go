package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const maxScanFiles = 50000

type fileStamp struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime"`
}

type scanStats struct {
	JavaFiles  int   `json:"javaFiles"`
	Endpoints  int   `json:"endpoints"`
	Unresolved int   `json:"unresolved"`
	DurationMs int64 `json:"durationMs"`
	Truncated  bool  `json:"truncated"`
}

type scanResult struct {
	Entries []Entry
	Files   []fileStamp
	Stats   scanStats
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

func collectSourceFiles(root string) (javaFiles []string, stamps []fileStamp, truncated bool, err error) {
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, inErr error) error {
		if inErr != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		name := d.Name()
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			if name == "target" || name == "build" || name == "out" || name == "node_modules" || name == ".git" || name == ".winc" {
				return fs.SkipDir
			}
			if d.Type()&os.ModeSymlink != 0 {
				return fs.SkipDir
			}
			if name == "test" && filepath.Base(filepath.Dir(path)) == "src" {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, ".java") {
			if len(javaFiles) >= maxScanFiles {
				truncated = true
				return fs.SkipAll
			}
			info, ierr := d.Info()
			if ierr != nil {
				return nil
			}
			javaFiles = append(javaFiles, path)
			stamps = append(stamps, fileStamp{Path: relSlash, Size: info.Size(), ModTime: info.ModTime().UnixNano()})
		} else if lower == "pom.xml" {
			info, ierr := d.Info()
			if ierr != nil {
				return nil
			}
			stamps = append(stamps, fileStamp{Path: relSlash, Size: info.Size(), ModTime: info.ModTime().UnixNano()})
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, fs.SkipAll) {
		return nil, nil, truncated, walkErr
	}
	sort.Strings(javaFiles)
	sort.Slice(stamps, func(i, j int) bool { return stamps[i].Path < stamps[j].Path })
	return javaFiles, stamps, truncated, nil
}

func currentFingerprints(root string) ([]fileStamp, bool, error) {
	_, stamps, truncated, err := collectSourceFiles(root)
	return stamps, truncated, err
}

func stampsEqual(a, b []fileStamp) bool {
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

func stripJavaComments(src string) string {
	b := []byte(src)
	out := make([]byte, len(b))
	copy(out, b)
	const (
		stateCode = iota
		stateLineComment
		stateBlockComment
		stateString
		stateChar
	)
	state := stateCode
	escaped := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch state {
		case stateCode:
			if c == '/' && i+1 < len(b) && b[i+1] == '/' {
				out[i], out[i+1] = ' ', ' '
				i++
				state = stateLineComment
			} else if c == '/' && i+1 < len(b) && b[i+1] == '*' {
				out[i], out[i+1] = ' ', ' '
				i++
				state = stateBlockComment
			} else if c == '"' {
				state = stateString
				escaped = false
			} else if c == '\'' {
				state = stateChar
				escaped = false
			}
		case stateLineComment:
			if c == '\n' || c == '\r' {
				state = stateCode
			} else {
				out[i] = ' '
			}
		case stateBlockComment:
			if c == '*' && i+1 < len(b) && b[i+1] == '/' {
				out[i], out[i+1] = ' ', ' '
				i++
				state = stateCode
			} else if c != '\n' && c != '\r' {
				out[i] = ' '
			}
		case stateString:
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' || c == '\n' || c == '\r' {
				state = stateCode
			}
		case stateChar:
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '\'' || c == '\n' || c == '\r' {
				state = stateCode
			}
		}
	}
	return string(out)
}

func maskJavaLiterals(codeNoComments string) string {
	b := []byte(codeNoComments)
	out := make([]byte, len(b))
	copy(out, b)
	state := 0 // 0 code, 1 string, 2 char
	escaped := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch state {
		case 0:
			if c == '"' {
				out[i] = ' '
				state = 1
				escaped = false
			} else if c == '\'' {
				out[i] = ' '
				state = 2
				escaped = false
			}
		case 1:
			if escaped {
				escaped = false
				out[i] = ' '
			} else if c == '\\' {
				escaped = true
				out[i] = ' '
			} else {
				if c == '"' || c == '\n' || c == '\r' {
					state = 0
				}
				if c != '\n' && c != '\r' {
					out[i] = ' '
				}
			}
		case 2:
			if escaped {
				escaped = false
				out[i] = ' '
			} else if c == '\\' {
				escaped = true
				out[i] = ' '
			} else {
				if c == '\'' || c == '\n' || c == '\r' {
					state = 0
				}
				if c != '\n' && c != '\r' {
					out[i] = ' '
				}
			}
		}
	}
	return string(out)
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

func prefixStart(mask string, depths []int, idx int) int {
	parenAt := make([]int, idx)
	paren := 0
	for i := 0; i < idx && i < len(mask); i++ {
		parenAt[i] = paren
		switch mask[i] {
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		}
	}
	for i := idx - 1; i >= 0; i-- {
		// Ignore tokens inside parentheses (e.g. annotation arguments like
		// @RequestMapping({ "/a" }) whose closing brace is at depth 0 again).
		if i < len(parenAt) && parenAt[i] != 0 {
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

func buildControllerAnnotationSet(javaFiles []string) map[string]bool {
	set := map[string]bool{"Controller": true, "RestController": true}
	meta := map[string][]string{}
	re := regexp.MustCompile(`@interface\s+([A-Za-z_$][A-Za-z0-9_$]*)`)
	for _, file := range javaFiles {
		data, err := os.ReadFile(file)
		if err != nil || !bytes.Contains(data, []byte("@interface")) {
			continue
		}
		code := stripJavaComments(string(data))
		mask := maskJavaLiterals(code)
		starts := lineStartsOf(code)
		depths := computeDepths(mask)
		for _, loc := range re.FindAllStringSubmatchIndex(mask, -1) {
			name := mask[loc[2]:loc[3]]
			start := prefixStart(mask, depths, loc[0])
			anns := extractAnnotations(code, mask, start, loc[0], starts)
			for _, ann := range anns {
				meta[name] = append(meta[name], ann.Name)
			}
		}
	}
	changed := true
	for changed {
		changed = false
		for name, parents := range meta {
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

type moduleResolver struct {
	root     string
	cache    map[string]string
	pomCache map[string]string
}

var pomParentRe = regexp.MustCompile(`(?s)<parent>.*?</parent>`)
var pomCommentRe = regexp.MustCompile(`(?s)<!--.*?-->`)
var pomArtifactRe = regexp.MustCompile(`(?s)<artifactId>\s*([^<]+?)\s*</artifactId>`)

func parsePomArtifactID(path string) string {
	data, err := os.ReadFile(path)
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

func (m *moduleResolver) resolve(filePath string) string {
	dir := filepath.Dir(filePath)
	if name, ok := m.cache[dir]; ok {
		return name
	}
	for d := dir; ; {
		if name, ok := m.pomCache[d]; ok {
			if name == "" {
				rel, _ := filepath.Rel(m.root, d)
				if rel == "." {
					name = "(root)"
				} else {
					name = filepath.ToSlash(rel)
				}
			}
			m.cache[dir] = name
			return name
		}
		pomPath := filepath.Join(d, "pom.xml")
		if info, err := os.Stat(pomPath); err == nil && !info.IsDir() {
			artifact := parsePomArtifactID(pomPath)
			m.pomCache[d] = artifact
			name := artifact
			if name == "" {
				rel, _ := filepath.Rel(m.root, d)
				if rel == "." {
					name = "(root)"
				} else {
					name = filepath.ToSlash(rel)
				}
			}
			m.cache[dir] = name
			return name
		}
		if d == m.root {
			break
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	rel, _ := filepath.Rel(m.root, dir)
	if rel == "." {
		return "(root)"
	}
	first := strings.Split(filepath.ToSlash(rel), "/")[0]
	if first == "" {
		return "(root)"
	}
	return first
}

func parseControllerMethods(code, mask string, starts []int, bodyStart, bodyEnd int) []javaMethod {
	depths := computeDepths(mask)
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

func scanWorkspace(root string) scanResult {
	start := time.Now()
	result := scanResult{Entries: []Entry{}}
	javaFiles, stamps, truncated, err := collectSourceFiles(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "扫描工作区失败:", err)
	}
	result.Files = stamps
	result.Stats.JavaFiles = len(javaFiles)
	result.Stats.Truncated = truncated
	controllerAnnotations := buildControllerAnnotationSet(javaFiles)
	modules := &moduleResolver{root: root, cache: map[string]string{}, pomCache: map[string]string{}}
	classRe := regexp.MustCompile(`\bclass\s+([A-Za-z_$][A-Za-z0-9_$]*)`)
	for _, file := range javaFiles {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		code := stripJavaComments(string(data))
		mask := maskJavaLiterals(code)
		starts := lineStartsOf(code)
		depths := computeDepths(mask)
		rel, rerr := filepath.Rel(root, file)
		if rerr != nil {
			continue
		}
		relSlash := filepath.ToSlash(rel)
		for _, loc := range classRe.FindAllStringSubmatchIndex(mask, -1) {
			classKw := loc[0]
			if depths[classKw] != 0 {
				continue
			}
			className := mask[loc[2]:loc[3]]
			prefixStartIdx := prefixStart(mask, depths, classKw)
			prefix := mask[prefixStartIdx:classKw]
			if regexp.MustCompile(`\babstract\b`).MatchString(prefix) {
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
			module := modules.resolve(file)
			methods := parseControllerMethods(code, mask, starts, openBrace+1, closeBrace)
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
							result.Entries = append(result.Entries, Entry{
								Value:      value,
								Label:      fmt.Sprintf("[路径未解析] %s %s · %s · %s · %s", httpMethod, raw, module, controllerMethod, value),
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
								result.Entries = append(result.Entries, Entry{
									Value:      value,
									Label:      fmt.Sprintf("%s %s · %s · %s · %s", httpMethod, fullPath, module, controllerMethod, value),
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
	}
	result.Stats.Endpoints = len(result.Entries)
	for _, entry := range result.Entries {
		if entry.Unresolved {
			result.Stats.Unresolved++
		}
	}
	result.Stats.DurationMs = time.Since(start).Milliseconds()
	return result
}