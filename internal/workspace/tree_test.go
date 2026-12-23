package workspace

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestIgnoredLeafKeepsVisibleSiblings(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	git("init", "-q")
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", "*.tmp\nbuild/\n")
	write("src/lib/visible.go", "visible")
	write("src/lib/tracked.tmp", "tracked")
	git("add", "-f", "src/lib/visible.go", "src/lib/tracked.tmp")
	write("src/lib/cache.tmp", "ignored")
	write("other/deep/cache.tmp", "ignored")
	write("other/deep/visible.go", "visible")
	write("logs/only.tmp", "ignored")
	write("logs/build/result", "ignored")
	write("src/build/output.go", "ignored")
	ctx := context.Background()
	index, err := Index(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, entry := range index.Entries {
		rel, _ := filepath.Rel(root, entry.Path)
		paths = append(paths, rel)
	}
	want := []string{"logs", "other", "other/deep", "other/deep/visible.go", "src", "src/lib", "src/lib/tracked.tmp", "src/lib/visible.go", ".gitignore"}
	if !slices.Equal(paths, want) {
		t.Fatal("unexpected index", paths)
	}
	if result, err := Search(ctx, root, "visible.go"); err != nil || len(result.Entries) != 2 {
		t.Fatal("missing search matches", result, err)
	}
}

func TestLazyTreeSearchAndRootBoundary(t *testing.T) {
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, "sub"), 0700)
	os.Mkdir(filepath.Join(root, "node_modules"), 0700)
	os.WriteFile(filepath.Join(root, "sub", "中文.go"), []byte("package x"), 0600)
	os.WriteFile(filepath.Join(root, "node_modules", "secret.go"), nil, 0600)
	os.Symlink(root, filepath.Join(root, "loop"))
	entries, e := ReadDir(context.Background(), root, root)
	if e != nil || len(entries) != 3 {
		t.Fatal(entries, e)
	}
	result, e := Search(context.Background(), root, ".go")
	if e != nil || len(result.Entries) != 1 || result.Entries[0].Name != "中文.go" {
		t.Fatal(result, e)
	}
	if Contains(root, root+"-outside/file") {
		t.Fatal("prefix collision accepted")
	}
	if _, e = ReadDir(context.Background(), root, filepath.Join(root, "loop")); e == nil {
		t.Fatal("symlink traversed")
	}
}

func TestIndexListsFilesAndDirectoriesWithoutDependencies(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "sub", "deep"), 0700)
	os.WriteFile(filepath.Join(root, "sub", "deep", "file.go"), nil, 0600)
	os.WriteFile(filepath.Join(root, "top.md"), nil, 0600)
	os.Mkdir(filepath.Join(root, "node_modules"), 0700)
	os.WriteFile(filepath.Join(root, "node_modules", "dep.js"), nil, 0600)
	result, err := Index(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	var dirs, files []string
	for _, e := range result.Entries {
		rel, _ := filepath.Rel(root, e.Path)
		if e.Dir {
			dirs = append(dirs, rel)
		} else {
			files = append(files, rel)
		}
	}
	if !slices.Contains(dirs, "sub") || !slices.Contains(dirs, filepath.Join("sub", "deep")) {
		t.Fatal(dirs)
	}
	if !slices.Contains(files, filepath.Join("sub", "deep", "file.go")) || !slices.Contains(files, "top.md") {
		t.Fatal(files)
	}
	if slices.Contains(dirs, "node_modules") || slices.Contains(files, filepath.Join("node_modules", "dep.js")) {
		t.Fatal("dependency directory indexed")
	}
}

func TestContentSearchScopeSkipsAndTruncates(t *testing.T) {
	root := t.TempDir()
	write := func(rel, text string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("main.go", "package main\n// 你好 Sasa\nfunc main() {}\n")
	write("sub/note.md", "Needle line\nneedle 你好 second\n")
	write("node_modules/pkg/x.go", "needle hidden\n")
	write("binary.bin", "needle\x00inside\n")
	var many strings.Builder
	for range 120 {
		many.WriteString("needle line\n")
	}
	write("many.txt", many.String())

	result, err := SearchContent(context.Background(), root, ContentQuery{Text: "needle"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Matches) != 102 || !result.Truncated {
		t.Fatal("expected 100 capped lines plus 2 note matches and truncation", len(result.Matches), result.Truncated)
	}
	byPath := map[string][]ContentMatch{}
	for _, m := range result.Matches {
		byPath[m.Path] = append(byPath[m.Path], m)
	}
	if len(byPath[filepath.Join(root, "many.txt")]) != 100 || len(byPath[filepath.Join(root, "sub", "note.md")]) != 2 {
		t.Fatal("matches grouped by path wrong", byPath)
	}
	if len(byPath[filepath.Join(root, "binary.bin")]) != 0 || len(byPath[filepath.Join(root, "node_modules", "pkg", "x.go")]) != 0 {
		t.Fatal("binary or skipped directory leaked matches")
	}
	second := byPath[filepath.Join(root, "sub", "note.md")][1]
	if second.Line != 2 || second.Col != 1 || !strings.Contains(second.Text, "needle 你好 second") || !slices.Equal(second.Ranges, []MatchRange{{0, 6}}) {
		t.Fatal("match location or preview wrong", second)
	}

	cjk, err := SearchContent(context.Background(), root, ContentQuery{Text: "sasa"})
	if err != nil || len(cjk.Matches) != 1 {
		t.Fatal(cjk, err)
	}
	if hit := cjk.Matches[0]; hit.Line != 2 || hit.Col != 7 || !slices.Equal(hit.Ranges, []MatchRange{{6, 10}}) {
		t.Fatal("CJK column misaligned", hit)
	}

	scoped, err := SearchContent(context.Background(), root, ContentQuery{Text: "needle", Include: "./sub"})
	if err != nil || len(scoped.Matches) != 2 || scoped.Truncated {
		t.Fatal("scoped search wrong", scoped, err)
	}
	if escaped, err := SearchContent(context.Background(), root, ContentQuery{Text: "needle", Include: "./../"}); err != nil || len(escaped.Matches) != 0 {
		t.Fatal("search escaped workspace root", escaped, err)
	}
	if names, err := Search(context.Background(), filepath.Join(root, "sub"), "note"); err != nil || len(names.Entries) != 1 {
		t.Fatal("scoped filename search wrong", names, err)
	}
}

func TestContentSearchOptionsAndGlobs(t *testing.T) {
	root := t.TempDir()
	write := func(rel, text string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/ui/view.go", "Mode mode modeline\n\tx := 0o111 // 111\n")
	write("internal/ui/view_test.go", "mode\n")
	write("internal/testdata/fixture.go", "mode\n")
	write("cmd/main.go", "mode\n")
	write("README.md", "mode\n")
	write("node_modules/pkg/index.js", "mode\n")
	search := func(q ContentQuery) []string {
		t.Helper()
		result, err := SearchContent(context.Background(), root, q)
		if err != nil {
			t.Fatal(q, err)
		}
		var hits []string
		for _, m := range result.Matches {
			hits = append(hits, fmt.Sprintf("%s:%d:%d:%d", filepath.ToSlash(strings.TrimPrefix(m.Path, root+string(filepath.Separator))), m.Line, m.Col, m.Count()))
		}
		return hits
	}
	want := func(name string, got []string, expected ...string) {
		t.Helper()
		if !slices.Equal(got, expected) {
			t.Fatalf("%s: got %q want %q", name, got, expected)
		}
	}
	want("case insensitive", search(ContentQuery{Text: "mode", Include: "./internal/ui"}), "internal/ui/view.go:1:1:3", "internal/ui/view_test.go:1:1:1")
	want("match case", search(ContentQuery{Text: "Mode", MatchCase: true, Include: "./internal/ui"}), "internal/ui/view.go:1:1:1")
	want("whole word", search(ContentQuery{Text: "mode", WholeWord: true, Include: "view.go"}), "internal/ui/view.go:1:1:2")
	want("regex", search(ContentQuery{Text: `0o?1{3}`, Regex: true, Include: "*.go", Exclude: "*_test.go"}), "internal/ui/view.go:2:7:1")
	want("unanchored folder glob", search(ContentQuery{Text: "mode", Include: "cmd"}), "cmd/main.go:1:1:1")
	want("braces and double star", search(ContentQuery{Text: "mode", Include: "./internal/**/*.go", Exclude: "{testdata,ui}"}))
	want("exclude folder", search(ContentQuery{Text: "mode", Include: "./internal", Exclude: "**/testdata, *_test.go"}), "internal/ui/view.go:1:1:3")
	want("default skips dependencies", search(ContentQuery{Text: "mode", Include: "*.js"}))
	want("search ignored", search(ContentQuery{Text: "mode", Include: "*.js", SearchIgnored: true}), "node_modules/pkg/index.js:1:1:1")
	want("anchored file", search(ContentQuery{Text: "mode", Include: "./README.md"}), "README.md:1:1:1")
	if _, err := SearchContent(context.Background(), root, ContentQuery{Text: "(", Regex: true}); err == nil || !strings.Contains(err.Error(), "正则表达式无效") {
		t.Fatal("invalid regex accepted", err)
	}
	if _, err := SearchContent(context.Background(), root, ContentQuery{Text: "x", Include: "{a,b"}); err == nil || !strings.Contains(err.Error(), "文件模式无效") {
		t.Fatal("invalid glob accepted", err)
	}
}

func TestContentSearchGlobsAcrossBackends(t *testing.T) {
	for _, backend := range []string{"ripgrep", "walker"} {
		t.Run(backend, func(t *testing.T) {
			if backend == "walker" {
				t.Setenv("PATH", t.TempDir())
			} else if _, err := exec.LookPath("rg"); err != nil {
				t.Skip("ripgrep unavailable")
			}
			root := t.TempDir()
			for _, rel := range []string{
				"workspace/root.go",
				"deep/workspace/deep.go",
				"cmd/main.go",
				"nested/cmd/deep.go",
				"foo/a.go",
				"deep/foo/b.go",
				"workspace/sub/c.go",
				"中文目录/说明.txt",
				"deep/中文目录/说明.txt",
				"other.txt",
			} {
				path := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("needle\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			search := func(q ContentQuery) []string {
				t.Helper()
				q.Text = "needle"
				if backend == "ripgrep" {
					matches, _, ok := searchContentRipgrep(t.Context(), root, q)
					if !ok {
						t.Fatal("ripgrep search failed")
					}
					var paths []string
					for _, match := range matches {
						paths = append(paths, slashRel(root, match.Path))
					}
					return paths
				}
				result, err := SearchContent(t.Context(), root, q)
				if err != nil {
					t.Fatal(err)
				}
				var paths []string
				for _, match := range result.Matches {
					paths = append(paths, slashRel(root, match.Path))
				}
				return paths
			}
			for _, test := range []struct {
				name    string
				include string
				exclude string
				want    []string
			}{
				{"unanchored path glob", "workspace/*.go", "", []string{"deep/workspace/deep.go", "workspace/root.go"}},
				{"root anchored path glob", "./workspace/*.go", "", []string{"workspace/root.go"}},
				{"unanchored folder", "cmd", "", []string{"cmd/main.go", "nested/cmd/deep.go"}},
				{"wildcard folder", "workspace/*", "", []string{"deep/workspace/deep.go", "workspace/sub/c.go", "workspace/root.go"}},
				{"brace folders", "{cmd,foo}", "", []string{"cmd/main.go", "deep/foo/b.go", "foo/a.go", "nested/cmd/deep.go"}},
				{"wildcard name", "foo*", "", []string{"deep/foo/b.go", "foo/a.go"}},
				{"wildcard directory name", "work*", "", []string{"deep/workspace/deep.go", "workspace/sub/c.go", "workspace/root.go"}},
				{"chinese include", "中文目录", "", []string{"deep/中文目录/说明.txt", "中文目录/说明.txt"}},
				{"chinese exclude", "", "中文目录", []string{"cmd/main.go", "deep/foo/b.go", "deep/workspace/deep.go", "foo/a.go", "nested/cmd/deep.go", "workspace/sub/c.go", "workspace/root.go", "other.txt"}},
			} {
				t.Run(test.name, func(t *testing.T) {
					got := search(ContentQuery{Include: test.include, Exclude: test.exclude})
					if !slices.Equal(got, test.want) {
						t.Fatalf("got %q, want %q", got, test.want)
					}
				})
			}
		})
	}
}

func TestWholeWordLimitsCountAcceptedMatches(t *testing.T) {
	for _, backend := range []string{"ripgrep", "walker"} {
		t.Run(backend, func(t *testing.T) {
			if backend == "walker" {
				t.Setenv("PATH", t.TempDir())
			} else if _, err := exec.LookPath("rg"); err != nil {
				t.Skip("ripgrep unavailable")
			}
			search := func(t *testing.T, root string) ContentSearchResult {
				t.Helper()
				query := ContentQuery{Text: "id", WholeWord: true}
				if backend == "ripgrep" {
					matches, truncated, ok := searchContentRipgrep(t.Context(), root, query)
					if !ok {
						t.Fatal("ripgrep search failed")
					}
					return ContentSearchResult{Matches: matches, Truncated: truncated}
				}
				result, err := SearchContent(t.Context(), root, query)
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			prefix := strings.Repeat("identifier\n", contentSearchMaxFileMatch+1)
			longLine := strings.Repeat("id_ ", contentSearchMaxLineRanges+1) + "ID\u0301"
			for _, test := range []struct {
				name, text      string
				hits, line, col int
				truncated       bool
			}{
				{"late line", prefix + "id\n", 1, contentSearchMaxFileMatch + 2, 1, false},
				{"late column", longLine, 1, 1, len(longLine) - len("ID\u0301") + 1, false},
				{"exact limit", strings.Repeat("id\n", contentSearchMaxFileMatch) + prefix, contentSearchMaxFileMatch, 1, 1, false},
				{"over limit", prefix + strings.Repeat("id\n", contentSearchMaxFileMatch+1), contentSearchMaxFileMatch, contentSearchMaxFileMatch + 2, 1, true},
			} {
				t.Run(test.name, func(t *testing.T) {
					root := t.TempDir()
					if err := os.WriteFile(filepath.Join(root, "input.txt"), []byte(test.text), 0600); err != nil {
						t.Fatal(err)
					}
					result := search(t, root)
					if len(result.Matches) != test.hits || result.Truncated != test.truncated {
						t.Fatalf("got %d lines, truncated=%v; want %d, %v", len(result.Matches), result.Truncated, test.hits, test.truncated)
					}
					if first := result.Matches[0]; first.Line != test.line || first.Col != test.col {
						t.Fatalf("first match at %d:%d, want %d:%d", first.Line, first.Col, test.line, test.col)
					}
				})
			}
			t.Run("workspace limit", func(t *testing.T) {
				root := t.TempDir()
				for count := 0; count < contentSearchMaxMatches; count += contentSearchMaxFileMatch {
					size := min(contentSearchMaxFileMatch, contentSearchMaxMatches-count)
					path := filepath.Join(root, fmt.Sprintf("matches-%04d.txt", count))
					if err := os.WriteFile(path, []byte(strings.Repeat("id\n", size)), 0600); err != nil {
						t.Fatal(err)
					}
				}
				for _, extra := range []string{"", "id"} {
					if err := os.WriteFile(filepath.Join(root, "tail.txt"), []byte(prefix+extra), 0600); err != nil {
						t.Fatal(err)
					}
					result := search(t, root)
					if len(result.Matches) != contentSearchMaxMatches || result.Truncated != (extra != "") {
						t.Fatalf("extra=%q: got %d lines, truncated=%v", extra, len(result.Matches), result.Truncated)
					}
				}
			})
		})
	}
}

func TestMatchPreviewRangesOnLongLines(t *testing.T) {
	line := "    " + strings.Repeat("中", 300) + "needle" + strings.Repeat("x", 300)
	start := strings.Index(line, "needle")
	text, ranges := matchPreview(line, [][]int{{start, start + len("needle")}})
	runes := []rune(text)
	if len(ranges) != 1 || string(runes[ranges[0].Start:ranges[0].End]) != "needle" || !strings.HasPrefix(text, "…") || !strings.HasSuffix(text, "…") {
		t.Fatal("long line preview lost the match", ranges, text)
	}
	line = "\t// " + strings.Repeat("word ", 12) + "needle tail"
	start = strings.Index(line, "needle")
	text, ranges = matchPreview(line, [][]int{{start, start + len("needle")}})
	if len(ranges) != 1 || ranges[0].Start != 1+contentSearchPreviewLeadIn || !strings.HasPrefix(text, "…") || !strings.HasSuffix(text, "needle tail") {
		t.Fatal("narrow panel preview should start shortly before the match", ranges, text)
	}
	text, ranges = matchPreview("  short needle", [][]int{{8, 14}})
	if text != "short needle" || ranges[0] != (MatchRange{6, 12}) {
		t.Fatal("short line preview changed", ranges, text)
	}
}

func TestNaturalOrder(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"file10.go", "file02.go", "file2.go", "File1.go"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := ReadDir(context.Background(), root, root)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name)
	}
	if !slices.Equal(names, []string{"File1.go", "file2.go", "file02.go", "file10.go"}) {
		t.Fatal("not natural order", names)
	}
}

func TestReadDirThroughDirectorySymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	sub := filepath.Join(outside, "sub")
	alias := filepath.Join(root, ".specs")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	for path, target := range map[string]string{
		alias:                         outside,
		filepath.Join(sub, "back"):    root,
		filepath.Join(root, "broken"): filepath.Join(outside, "missing"),
	} {
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sub, "plan.md"), []byte("linked document"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	entries, err := ReadDir(ctx, root, root)
	if err != nil || len(entries) != 2 || !entries[0].Dir || !entries[0].Link || entries[0].Path != alias || entries[1].Dir || !entries[1].Link {
		t.Fatal(entries, err)
	}
	entries, err = ReadDir(ctx, root, filepath.Join(alias, "sub"))
	want := filepath.Join(alias, "sub", "plan.md")
	if err != nil || len(entries) != 2 || entries[1].Path != want {
		t.Fatal(entries, err)
	}
	if _, err := ReadDir(ctx, root, filepath.Join(alias, "sub", "back", ".specs")); err == nil {
		t.Fatal("descended through a link back to an ancestor")
	}
	index, err := Index(ctx, root)
	if err != nil || len(index.Entries) != 0 {
		t.Fatal(index, err)
	}
}
