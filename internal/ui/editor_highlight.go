package ui

import (
	"context"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alecthomas/chroma/v2"
	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/editor"
	gitview "github.com/shenming0821/Sasa/internal/git"
	"github.com/shenming0821/Sasa/internal/storage"
)

func (a *App) requestHighlight(d *filePage) {
	a.requestHighlightAt(d, 0)
}

func (a *App) requestHighlightAt(d *filePage, height float32) {
	if d.buffer == nil || !a.canAsync() {
		return
	}
	buffer := d.buffer
	snapshot := buffer.Snapshot()
	a.requestEditorWidth(d, buffer, snapshot)
	if d.highlighting {
		return
	}
	language := d.language
	repair := d.highlightRepair
	refreshDocument := repair || d.highlightBuffer != buffer || d.highlightVersion != snapshot.Version() || d.highlightLanguage != language
	window := d.highlightWindow
	if !refreshDocument && !window.active {
		return
	}
	lineCount := snapshot.LineCount()
	scrollY := d.scroll.Y
	split := d.gitSplitShown && d.gitLeft != nil && d.gitRight != nil
	if split {
		lineCount, scrollY = len(d.gitPairs), d.gitSplitY
	}
	visibleFirst := min(lineCount-1, max(0, int(scrollY/20)))
	visibleRows := editorHighlightViewRows
	if height > 0 {
		visibleRows = int(height/20) + 2
	}
	visibleLast := min(lineCount-1, visibleFirst+visibleRows-1)
	if !refreshDocument && window.split == split && window.covers(visibleFirst, visibleLast, lineCount) {
		return
	}

	path := d.path
	review := d.gitReview
	sourcePath := path
	if d.gitCommit != "" && review != nil && review.Entry.Path != "" {
		sourcePath = review.Entry.Path
	}
	isFile := d.kind == "file"
	largeReadOnly := isFile && d.file.Reason == editor.LargeFileReadOnly
	decorate := isFile && (d.file.Reason == "" || largeReadOnly) || d.kind == "diff" && len(d.gitRows) > 0
	useWindow := isFile && (!refreshDocument || largeReadOnly || lineCount > editorHighlightWholeLines || snapshot.ByteLen() > editor.EditBytes)
	diffRows, pairs := d.gitRows, d.gitPairs
	sources := d.gitSyntaxSources
	var diffArea diffSyntaxViewport
	var diffWindow editorHighlightWindow
	if review != nil && len(diffRows) > 0 {
		diffArea, diffWindow = d.diffSyntaxViewport(split, visibleFirst, visibleLast, lineCount)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.highlightCancel = cancel
	d.highlighting = true
	d.highlightRepair = false
	baseline := d.highlightBaseline
	a.runHighlightTask(ctx, func() {
		current := func() bool {
			return a.files[d.id] == d && d.buffer == buffer && buffer.Version() == snapshot.Version() && d.path == path && d.language == language
		}
		publishPreview := func(preview, left, right []syntaxToken, previewWindow editorHighlightWindow) {
			a.update(func() {
				if ctx.Err() == nil && current() {
					d.highlights = preview
					d.gitLeftHighlights, d.gitRightHighlights = left, right
					d.highlightVersion = snapshot.Version()
					d.highlightBuffer = buffer
					d.highlightLanguage = language
					if isFile {
						d.highlightPaintSnapshot = snapshot
					}
					d.highlightWindow = previewWindow
				}
			})
		}
		var text string
		var ranges []syntaxToken
		var leftRanges, rightRanges []syntaxToken
		var resultWindow editorHighlightWindow
		var exact editorHighlightBaseline
		var verify bool
		defer func() {
			valid := ctx.Err() == nil
			cancel()
			select {
			case <-a.shutdown:
				return
			default:
			}
			a.update(func() {
				d.highlighting = false
				d.highlightCancel = nil
				if !valid || !current() {
					return
				}
				d.highlights = ranges
				d.highlightVersion = snapshot.Version()
				d.highlightBuffer = buffer
				d.highlightLanguage = language
				if isFile {
					d.highlightPaintSnapshot = snapshot
				}
				d.highlightWindow = resultWindow
				if review != nil {
					d.gitSyntaxSources = sources
					d.gitLeftHighlights, d.gitRightHighlights = leftRanges, rightRanges
				}
				if refreshDocument {
					d.modified = isFile && text != d.savedText
				}
				if verify {
					a.scheduleHighlightVerification(d, buffer, snapshot.Version(), path, language, height)
				} else if refreshDocument {
					d.highlightBaseline = exact
				}
			})
		}()
		if ctx.Err() != nil {
			return
		}
		lexer := editorLexerFor(sourcePath, language)
		whole := decorate && lexer != nil && !useWindow && snapshot.ByteLen() <= editor.EditBytes
		if whole && isFile && !repair && baseline.buffer == buffer && baseline.path == path && baseline.language == language {
			text = snapshot.String()
			if provisional, ok := incrementalEditorHighlight(ctx, lexer, baseline, text); ok {
				ranges, verify = provisional, baseline.text != text
				if !verify {
					exact = baseline
				}
				return
			}
		}
		if whole && isFile && !repair {
			first := max(0, visibleFirst-50)
			last := min(lineCount-1, first+max(200, visibleRows+50))
			lo, _ := snapshot.LineRange(first)
			_, hi := snapshot.LineRange(last)
			publishPreview(highlightText(ctx, lexer, snapshot.Slice(lo, hi), lo), nil, nil, editorHighlightWindow{})
		}
		if refreshDocument && ctx.Err() == nil && text == "" {
			text = snapshot.String()
		}
		if review != nil && decorate && lexer != nil && ctx.Err() == nil {
			if sources == nil {
				sources, ranges, leftRanges, rightRanges = prepareDiffSyntax(ctx, lexer, sourcePath, review, diffRows, pairs)
			}
			if sources != nil {
				ranges, leftRanges, rightRanges = diffArea.project(ctx, lexer, sources)
				resultWindow = diffWindow
				if refreshDocument {
					publishPreview(ranges, leftRanges, rightRanges, resultWindow)
				}
			}
		} else if whole && ctx.Err() == nil {
			var overflow bool
			ranges, overflow = collectHighlightText(ctx, lexer, text, 0, editorHighlightTokenLimit)
			if overflow {
				ranges = nil
				useWindow = isFile
			} else if isFile {
				exact = editorHighlightBaseline{buffer: buffer, path: path, language: language, text: text, tokens: ranges}
			}
		}
		if decorate && lexer != nil && useWindow && ctx.Err() == nil {
			sections := window.vueSections
			if refreshDocument {
				sections = nil
				if editorIsVueLanguage(path, language) {
					sections = indexVueHighlightSections(ctx, text)
				}
			}
			ranges, resultWindow = highlightViewport(ctx, lexer, snapshot, sections, visibleFirst, visibleLast)
			resultWindow.startTokens, resultWindow.endTokens = window.startTokens, window.endTokens
			if refreshDocument {
				resultWindow.cacheDocumentEnds(ctx, lexer, snapshot)
				publishPreview(ranges, nil, nil, resultWindow)
			}
		}
	})
}

func editorTextWidthForFont(ctx context.Context, text, family string, size, padding float32) float32 {
	width, _ := measureEditorWidth(ctx, text, native.Font{Family: family, Size: size}, padding, editorWidthCache{})
	return width
}

func highlightText(ctx context.Context, lexer chroma.Lexer, text string, offset int) []syntaxToken {
	ranges, overflow := collectHighlightText(ctx, lexer, text, offset, editorHighlightTokenLimit)
	if overflow {
		return nil
	}
	return ranges
}

const editorHighlightTokenLimit = 100_000

func collectHighlightText(ctx context.Context, lexer chroma.Lexer, text string, offset, limit int) ([]syntaxToken, bool) {
	if ctx.Err() != nil || text == "" {
		return nil, false
	}
	iter, err := lexer.Tokenise(&chroma.TokeniseOptions{State: "root", EnsureLF: false}, text)
	if err != nil {
		return nil, false
	}
	var ranges []syntaxToken
	for token := iter(); token != chroma.EOF; token = iter() {
		if ctx.Err() != nil {
			return nil, false
		}
		end := offset + utf8.RuneCountInString(token.Value)
		if end > offset && token.Type != chroma.Text && token.Type != chroma.TextWhitespace {
			if len(ranges) == limit {
				return ranges, true
			}
			ranges = append(ranges, syntaxToken{Start: offset, End: end, Type: token.Type})
		}
		offset = end
	}
	return ranges, false
}
func (a *App) showDiskComparison(source *filePage) {
	if source.buffer == nil {
		return
	}
	id := "conflict-" + editor.RecoveryID(source.root, source.path)
	if d := a.files[id]; d != nil {
		a.selectFile(d)
		if !d.loaded || d.err != "" {
			a.loadDiskComparison(source, d)
		}
		return
	}
	d := &filePage{id: id, root: source.root, path: source.path, kind: "diff", compare: "外部更改", loading: true, gitDiffState: gitDiffState{gitSplit: a.diffViewSplit()}}
	a.files[id] = d
	a.tabs = append(a.tabs, storage.Tab{ID: id, Kind: "diff", Workspace: d.root, Path: d.path, Compare: d.compare})
	a.selectFile(d)
	a.loadDiskComparison(source, d)
}
func (a *App) loadDiskComparison(source, d *filePage) {
	if source.buffer == nil {
		return
	}
	local := source.buffer.Snapshot()
	a.cancelFileRead(d)
	d.loading = true
	ctx, cancel := a.projectContext(5 * time.Second)
	d.readContext, d.readCancel = ctx, cancel
	a.runGitTaskContext(ctx, func() {
		defer cancel()
		var disk editor.File
		err := ctx.Err()
		if err == nil {
			disk, err = editor.Read(source.path)
		}
		text := ""
		if err == nil {
			text, err = gitview.CompareText(ctx, local.String(), disk.Text)
			if text == "" && err == nil {
				text = "本地编辑与磁盘版本相同"
			}
		}
		a.update(func() {
			if a.files[d.id] != d || d.readContext != ctx {
				return
			}
			d.readContext, d.readCancel = nil, nil
			d.loading = false
			if err != nil {
				d.err = err.Error()
				return
			}
			review := gitview.ParsePatch(text)
			review.BeforeText, review.BeforeKnown = local.String(), true
			a.gitSetDiffText(d, text, &review)
			d.file.Reason = "只读比较 · 本地编辑 ↔ 磁盘版本"
			d.comparisonSource, d.comparisonVersion = source.id, local.Version()
			d.comparisonDisk = disk
			d.comparisonStale = source.buffer == nil || source.buffer.Version() != local.Version()
		})
	})
}
func (a *App) tabTitle(tab storage.Tab) string {
	if tab.Kind == "terminal" {
		return "终端"
	}
	if tab.Kind == "empty" {
		return "新标签页"
	}
	if tab.Kind == "session" {
		for _, s := range a.sessions {
			if s.id == tab.SessionID {
				title := s.title()
				if title == "新会话" && s.saved.CustomTitle == "" {
					for _, message := range s.State.Messages {
						if message.Role == "user" {
							return title
						}
					}
					return "新标签页"
				}
				return title
			}
		}
		return "会话"
	}
	name := filepath.Base(tab.Path)
	rel, _ := filepath.Rel(tab.Workspace, tab.Path)
	parts := strings.Split(rel, string(filepath.Separator))
	needed := 1
	for _, other := range a.tabs {
		if other.ID == tab.ID || other.Kind == "session" || other.Kind == "terminal" || other.Kind == "empty" || other.Path == tab.Path && other.Workspace == tab.Workspace {
			continue
		}
		otherRel, _ := filepath.Rel(other.Workspace, other.Path)
		otherParts := strings.Split(otherRel, string(filepath.Separator))
		for n := 1; n <= len(parts) && n <= len(otherParts); n++ {
			if strings.Join(parts[len(parts)-n:], "/") != strings.Join(otherParts[len(otherParts)-n:], "/") {
				break
			}
			needed = max(needed, min(n+1, len(parts)))
			if n == len(parts) && n == len(otherParts) {
				var roots []string
				for _, candidate := range a.tabs {
					candidateRel, _ := filepath.Rel(candidate.Workspace, candidate.Path)
					if candidate.Kind != "session" && candidateRel == rel {
						roots = append(roots, candidate.Workspace)
					}
				}
				name = rel + " · " + workspaceTabLabel(tab.Workspace, roots)
			}
		}
	}
	if name == filepath.Base(tab.Path) && needed > 1 {
		name = strings.Join(parts[len(parts)-needed:], "/")
	}
	if tab.Kind == "diff" {
		name += " · " + tab.Compare
	}
	return name
}

func (a *App) tabTooltip(tab storage.Tab) string {
	if tab.Kind == "terminal" {
		return "终端 · " + tab.Workspace
	}
	if tab.Kind == "session" {
		for _, s := range a.sessions {
			if s.id == tab.SessionID {
				title := a.tabTitle(tab)
				if s.saved.Alias != "" {
					title += "\n" + s.saved.Alias + " · " + a.address(s, false).Model
				}
				if s.saved.Unread {
					title += "\n有未读回复"
				}
				return title
			}
		}
	}
	return a.tabTitle(tab)
}

func workspaceTabLabel(root string, roots []string) string {
	parts := strings.Split(filepath.Clean(root), string(filepath.Separator))
	for n := 1; n <= len(parts); n++ {
		label := strings.Join(parts[len(parts)-n:], string(filepath.Separator))
		unique := true
		for _, other := range roots {
			if filepath.Clean(other) == filepath.Clean(root) {
				continue
			}
			otherParts := strings.Split(filepath.Clean(other), string(filepath.Separator))
			if len(otherParts) >= n && label == strings.Join(otherParts[len(otherParts)-n:], string(filepath.Separator)) {
				unique = false
				break
			}
		}
		if unique {
			return label
		}
	}
	return root
}
