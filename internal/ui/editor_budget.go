package ui

import (
	"sort"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/workspace"
)

func (a *App) observeFile(d *filePage) {
	if d.buffer == nil {
		return
	}
	total := 0
	for _, other := range a.files {
		if other != d && other.dirty() {
			total += other.buffer.ByteLen()
		}
	}
	if d.buffer.Version() != d.observed.Version() && d.buffer.ByteLen()+total > 64<<20 {
		d.buffer.Restore(d.observed)
		d.observed = d.buffer.Snapshot()
		d.err = "未保存内容已达 64 MiB，已拒绝本次编辑；请先保存或关闭其他文件"
		d.resync = true
		return
	}
	d.observe()
}
func (a *App) trimEditorCaches() {
	total, history, colors := 0, 0, 0
	var hidden, cache []*filePage
	for _, d := range a.files {
		total += gitDocumentBytes(d)
		for _, s := range d.undo {
			history += s.ByteLen()
		}
		for _, s := range d.redo {
			history += s.ByteLen()
		}
		colors += d.highlightCacheBytes()
		if d.id != a.activeTab && d.loaded && !d.highlighting {
			cache = append(cache, d)
		}
		if d.id != a.activeTab && !d.dirty() && !d.saving && !d.checking && !d.highlighting && d.loaded && !d.loading {
			hidden = append(hidden, d)
		}
	}
	sort.Slice(cache, func(i, j int) bool { return cache[i].lastVisited.Before(cache[j].lastVisited) })
	sort.Slice(hidden, func(i, j int) bool { return hidden[i].lastVisited.Before(hidden[j].lastVisited) })
	for _, d := range cache {
		if size := d.highlightCacheBytes(); colors > 16<<20 && size > 0 {
			colors -= size
			d.syntaxRangeCache = nil
			d.highlights = nil
			d.gitLeftHighlights, d.gitRightHighlights = nil, nil
			// Fresh read-only buffers also have version zero. Mark the
			// document for a refresh when its colors are requested again.
			d.contentWidth, d.highlightVersion = 0, 0
			d.highlightBuffer = nil
			d.highlightPaintSnapshot = native.TextSnapshot{}
			d.highlightBaseline = editorHighlightBaseline{}
			d.cancelEditorHighlight()
			d.cancelEditorWidth()
			d.widthCache = editorWidthCache{}
			d.highlightWindow = editorHighlightWindow{}
		}
		if history > 32<<20 {
			for _, s := range d.undo {
				history -= s.ByteLen()
			}
			for _, s := range d.redo {
				history -= s.ByteLen()
			}
			d.undo = nil
			d.redo = nil
		}
	}
	for _, d := range hidden {
		if total > 64<<20 {
			total -= gitDocumentBytes(d)
			d.buffer = nil
			d.loaded = false
			d.syntaxRangeCache = nil
			d.highlightBuffer = nil
			d.highlightPaintSnapshot = native.TextSnapshot{}
			d.highlightBaseline = editorHighlightBaseline{}
			d.cancelEditorHighlight()
			d.cancelEditorWidth()
			d.widthCache = editorWidthCache{}
			d.highlights = nil
			d.highlightWindow = editorHighlightWindow{}
			d.file.Text = ""
			d.savedText = ""
			d.observed = native.TextSnapshot{}
			d.undo = nil
			d.redo = nil
			d.gitReview, d.gitLeft, d.gitRight, d.gitConflict = nil, nil, nil, nil
			d.gitLeftLines, d.gitRightLines = native.TextLines{}, native.TextLines{}
			d.gitRows = nil
			d.setDiffPairs(nil)
			d.gitMidGlow = nil
			d.gitSyntaxSources = nil
			d.gitLeftHighlights, d.gitRightHighlights = nil, nil
			d.wordMatchCache, d.gitSplitWords = wordMatchCache{}, wordMatchCache{}
			d.findBuffer, d.findScanBuffer = nil, nil
			d.findMatches, d.findScanned = nil, false
			d.gitSplitPendingSelection = nil
		}
	}
	// Release watchers once neither the selected workspace nor an open file uses them.
	for root, w := range a.workspaces {
		used := root == a.activeWorkspace
		for _, d := range a.files {
			used = used || d.root == root
		}
		if !used && w.watcher != nil {
			w.cancel()
			w.watcher.Close()
			w.watcher = nil
			w.filesRevision++
			w.searchQuery = ""
			w.children = map[string][]workspace.Entry{}
		}
	}
}

func (d *filePage) highlightCacheBytes() int {
	rangeBytes := 0
	for _, entry := range d.syntaxRangeCache {
		rangeBytes += cap(entry.ranges) * 32
	}
	extraTokens := 0
	if len(d.highlightBaseline.tokens) != 0 && (len(d.highlights) == 0 || &d.highlightBaseline.tokens[0] != &d.highlights[0]) {
		extraTokens = len(d.highlightBaseline.tokens)
	}
	return (len(d.highlights)+len(d.gitLeftHighlights)+len(d.gitRightHighlights)+
		len(d.highlightWindow.startTokens)+len(d.highlightWindow.endTokens)+extraTokens)*32 +
		len(d.highlightBaseline.text) + d.widthCache.bytes + rangeBytes
}

func gitDocumentBytes(d *filePage) int {
	total := 0
	for _, buffer := range []*native.TextBuffer{d.buffer, d.gitLeft, d.gitRight} {
		if buffer != nil {
			total += buffer.ByteLen()
		}
	}
	if d.gitReview != nil {
		total += len(d.gitReview.Patch) + len(d.gitReview.BeforeText)
	}
	total += len(d.gitRows)*64 + len(d.gitPairs)*128
	if d.gitSyntaxSources != nil {
		for _, side := range d.gitSyntaxSources {
			total += side.snapshot.ByteLen()
		}
	}
	if d.turnReview != nil {
		for _, f := range d.turnReview.files {
			total += len(f.Patch)
		}
	}
	if state := d.gitConflict; state != nil {
		total += len(state.sides.Base) + len(state.sides.Current) + len(state.sides.Incoming)
		for _, buffer := range []*native.TextBuffer{state.base, state.current, state.incoming} {
			if buffer != nil {
				total += buffer.ByteLen()
			}
		}
	}
	return total
}
