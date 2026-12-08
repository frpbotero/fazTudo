package quality

import (
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// vendorDirs hold third-party code copied into the repository. They join
// skipDirs (dependencies and build output): a file under any of them is not
// the project's own code, whatever its depth.
var vendorDirs = map[string]bool{
	"vendor": true, "vendors": true, "third_party": true, "third-party": true, "external": true,
	"distribution": true,
}

// generatedAttrs are the .gitattributes keys GitHub Linguist reads to tell
// vendored and generated files apart; projects already use them for that.
var generatedAttrs = []string{"linguist-vendored", "linguist-generated"}

// A generated marker is looked for in the first markerLines lines, read from
// at most markerBytes, where every generator puts it.
const (
	markerLines = 5
	markerBytes = 4 << 10
)

// IsGenerated reports whether rel (slash-separated, relative to root) is code
// nobody in the project writes by hand, so the static checks must not ask a
// story to rewrite it. A file is generated when:
//   - a directory on its path is a dependency, build-output or vendor one
//     (vendor/, third_party/, external/, dist/, build/, node_modules/…), or
//     its name says it is packed (*.min.*, *.bundle.*, *-bundle.*);
//   - the root .gitattributes marks it linguist-vendored or
//     linguist-generated;
//   - its first lines carry a generator's marker: "Code generated … DO NOT
//     EDIT" (the Go convention), "@generated", "auto-generated" or "This file
//     is generated", in any case.
//
// Long lines alone do not make a file generated: the readability check exists
// to catch a story that writes minified code into a source file, and a
// heuristic would let exactly that through. Third-party code copied anywhere
// else is declared in .gitattributes, where a reviewer sees it in the diff.
func IsGenerated(root, rel string) bool {
	return newGeneratedFilter(root).is(rel)
}

// generatedFilter answers IsGenerated for many files of one repository,
// reading its .gitattributes once.
type generatedFilter struct {
	root  string
	rules []attrRule
}

func newGeneratedFilter(root string) *generatedFilter {
	g := &generatedFilter{root: root}
	if text, ok := readFile(root, ".gitattributes"); ok {
		g.rules = parseGitattributes(text)
	}
	return g
}

func (g *generatedFilter) is(rel string) bool {
	rel = filepath.ToSlash(rel)
	return vendoredPath(rel) || attributed(g.rules, rel) || compiledJS(g.root, rel) || hasGeneratedMarker(filepath.Join(g.root, rel))
}

// compiledJS reports a JavaScript file shipped beside its type declarations
// (extension.js with extension.d.ts): the shape of a package's build output,
// such as an SDK copied into the repository. Hand-written JavaScript does
// not keep a .d.ts of the same name next to it.
func compiledJS(root, rel string) bool {
	ext := path.Ext(rel)
	if ext != ".js" && ext != ".mjs" && ext != ".cjs" {
		return false
	}
	decl := map[string]string{".js": ".d.ts", ".mjs": ".d.mts", ".cjs": ".d.cts"}[ext]
	_, err := os.Stat(filepath.Join(root, filepath.FromSlash(strings.TrimSuffix(rel, ext)+decl)))
	return err == nil
}

// vendoredPath reports a file under a dependency, build-output or vendor
// directory, or named as a packed bundle.
func vendoredPath(rel string) bool {
	segs := strings.Split(rel, "/")
	for _, dir := range segs[:len(segs)-1] {
		d := strings.ToLower(dir)
		if skipDirs[d] || vendorDirs[d] {
			return true
		}
	}
	base := strings.ToLower(segs[len(segs)-1])
	stem := strings.TrimSuffix(base, path.Ext(base))
	return strings.Contains(base, ".min.") || strings.Contains(base, ".bundle.") || strings.HasSuffix(stem, "-bundle")
}

// attrRule is one .gitattributes line that sets or unsets a generatedAttrs
// key for the paths its pattern matches.
type attrRule struct {
	pattern []string // slash-separated segments; "**" spans any number
	base    bool     // a pattern without a slash matches the file name at any depth
	attrs   map[string]bool
}

// parseGitattributes reads the lines that touch generatedAttrs. It follows
// git for what projects write in practice: "attr" and "attr=true" set,
// "-attr", "!attr" and "attr=false" unset, a pattern without a slash matches
// the file name at any depth, one with a slash is relative to the root, and
// "**" spans directories. Two leniencies keep it simple: a trailing slash
// matches everything below the directory (git would match nothing), and
// quoted patterns and macros are not supported.
func parseGitattributes(text string) []attrRule {
	var rules []attrRule
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		attrs := map[string]bool{}
		for _, f := range fields[1:] {
			name, value, hasValue := strings.Cut(f, "=")
			set := true
			switch {
			case strings.HasPrefix(name, "-"), strings.HasPrefix(name, "!"):
				name, set = name[1:], false
			case hasValue:
				set = value != "false"
			}
			for _, a := range generatedAttrs {
				if name == a {
					attrs[a] = set
				}
			}
		}
		if len(attrs) == 0 {
			continue
		}
		pattern := fields[0]
		if strings.HasSuffix(pattern, "/") {
			pattern += "**"
		}
		base := !strings.Contains(pattern, "/")
		pattern = strings.TrimPrefix(pattern, "/")
		rules = append(rules, attrRule{pattern: strings.Split(pattern, "/"), base: base, attrs: attrs})
	}
	return rules
}

// attributed reports whether the rules leave rel with a generatedAttrs key
// set. As in git, a later line overrides an earlier one.
func attributed(rules []attrRule, rel string) bool {
	state := map[string]bool{}
	segs := strings.Split(rel, "/")
	for _, r := range rules {
		target := segs
		if r.base {
			target = segs[len(segs)-1:]
		}
		if !matchSegments(r.pattern, target) {
			continue
		}
		for a, set := range r.attrs {
			state[a] = set
		}
	}
	for _, set := range state {
		if set {
			return true
		}
	}
	return false
}

// matchSegments matches path segments against pattern segments, each with
// path.Match, where a "**" segment matches zero or more segments.
func matchSegments(pattern, segs []string) bool {
	if len(pattern) == 0 {
		return len(segs) == 0
	}
	if pattern[0] == "**" {
		for i := 0; i <= len(segs); i++ {
			if matchSegments(pattern[1:], segs[i:]) {
				return true
			}
		}
		return false
	}
	if len(segs) == 0 {
		return false
	}
	ok, err := path.Match(pattern[0], segs[0])
	return ok && err == nil && matchSegments(pattern[1:], segs[1:])
}

// hasGeneratedMarker reports a generator's marker in the file's first lines.
func hasGeneratedMarker(file string) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	head, err := io.ReadAll(io.LimitReader(f, markerBytes))
	if err != nil {
		return false
	}
	lines := strings.SplitN(strings.ToLower(string(head)), "\n", markerLines+1)
	if len(lines) > markerLines {
		lines = lines[:markerLines]
	}
	text := strings.Join(lines, "\n")
	return strings.Contains(text, "code generated") && strings.Contains(text, "do not edit") ||
		strings.Contains(text, "@generated") ||
		strings.Contains(text, "auto-generated") ||
		strings.Contains(text, "this file is generated")
}
