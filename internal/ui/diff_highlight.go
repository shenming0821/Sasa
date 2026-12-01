package ui

import (
	"context"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/alecthomas/chroma/v2"
	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/editor"
	gitview "github.com/shenming0821/Sasa/internal/git"
)

func diffWholeTokens(ctx context.Context, lexer chroma.Lexer, text string) ([]syntaxToken, bool) {
	if len(text) > editor.EditBytes || strings.Count(text, "\n") > editorHighlightWholeLines {
		return nil, true
	}
	return collectHighlightText(ctx, lexer, text, 0, editorHighlightTokenLimit)
}

func diffHighlightSources(review *gitview.Review) (string, string) {
	rows := diffSourceRows(review)
	return diffHighlightSource(rows, true), diffHighlightSource(rows, false)
}

// diffHighlightSource uses the uninterrupted source from the start of a
// version. A sparse historical patch may be missing earlier lexer context.
func diffHighlightSource(rows []diffCodeRow, old bool) string {
	var text strings.Builder
	nextLine := 1
	for _, row := range rows {
		line := row.next
		if old {
			line = row.old
		}
		if line == 0 {
			continue
		}
		if line != nextLine {
			break
		}
		text.WriteString(row.text)
		text.WriteByte('\n')
		nextLine++
	}
	return text.String()
}

// Keep each side in source order so a fold or alignment filler cannot
// change the lexer context. Only the display rows around the viewport
// need projected tokens, including when two distant hunks are adjacent.
type diffSyntaxSource struct {
	snapshot native.TextSnapshot
	sections []vueHighlightSection
}

func newDiffSyntaxSource(ctx context.Context, path, text string) diffSyntaxSource {
	source := diffSyntaxSource{snapshot: native.NewTextBuffer(text).Snapshot()}
	if strings.EqualFold(filepath.Ext(path), ".vue") {
		source.sections = indexVueHighlightSections(ctx, text)
	}
	return source
}

func (s diffSyntaxSource) project(ctx context.Context, lexer chroma.Lexer, rows []diffHighlightRow, offset int) []syntaxToken {
	var result, tokens []syntaxToken
	last := -1
	for _, row := range rows {
		if ctx.Err() != nil {
			return nil
		}
		target := row.line - 1
		start := offset
		offset += row.length + 1
		if target < 0 || row.length == 0 || target >= s.snapshot.LineCount() {
			continue
		}
		if target > last {
			var window editorHighlightWindow
			tokens, window = highlightViewport(ctx, lexer, s.snapshot, s.sections, target, target)
			last = window.last
		}
		from, to := s.snapshot.LineRange(target)
		if to-from != row.length {
			continue
		}
		for len(tokens) > 0 && tokens[0].End <= from {
			tokens = tokens[1:]
		}
		for _, t := range tokens {
			if t.Start >= to {
				break
			}
			result = append(result, syntaxToken{start + max(t.Start, from) - from, start + min(t.End, to) - from, t.Type})
		}
	}
	return result
}

type diffSyntaxViewport struct {
	inline                  []diffCodeRow
	pairs                   []diffCodePair
	leftOffset, rightOffset int
}

func (d *filePage) diffSyntaxViewport(split bool, first, last, count int) (diffSyntaxViewport, editorHighlightWindow) {
	window := editorHighlightWindow{
		active: true, split: split, margin: editorHighlightAhead,
		first: max(0, first-2*editorHighlightAhead),
		last:  min(count-1, last+2*editorHighlightAhead),
	}
	from, end := window.first, window.last+1
	if split {
		left, _ := d.gitLeft.Snapshot().LineRange(from)
		right, _ := d.gitRight.Snapshot().LineRange(from)
		return diffSyntaxViewport{pairs: d.gitPairs[from:end], leftOffset: left, rightOffset: right}, window
	}
	offset, _ := d.buffer.Snapshot().LineRange(from)
	return diffSyntaxViewport{inline: d.gitRows[from:end], leftOffset: offset, rightOffset: offset}, window
}

// Small reviews keep both layouts ready. If either side outgrows the
// whole-file lexer budget, keep the two source snapshots for scrolling.
func prepareDiffSyntax(ctx context.Context, lexer chroma.Lexer, path string, review *gitview.Review, rows []diffCodeRow, pairs []diffCodePair) (sources *[2]diffSyntaxSource, inline, left, right []syntaxToken) {
	old, next := diffHighlightSources(review)
	oldTokens, oldLarge := diffWholeTokens(ctx, lexer, old)
	if !oldLarge {
		nextTokens, nextLarge := diffWholeTokens(ctx, lexer, next)
		if !nextLarge {
			inlineOld, inlineNext := diffInlineHighlightRows(rows)
			inline = mergeDiffTokens(projectDiffTokens(oldTokens, old, inlineOld), projectDiffTokens(nextTokens, next, inlineNext))
			leftRows, rightRows := diffPairRows(pairs)
			left = projectDiffTokens(oldTokens, old, diffHighlightRows(leftRows, true))
			right = projectDiffTokens(nextTokens, next, diffHighlightRows(rightRows, false))
			return nil, inline, left, right
		}
	}
	return &[2]diffSyntaxSource{newDiffSyntaxSource(ctx, path, old), newDiffSyntaxSource(ctx, path, next)}, nil, nil, nil
}

func (v diffSyntaxViewport) project(ctx context.Context, lexer chroma.Lexer, sources *[2]diffSyntaxSource) (inline, left, right []syntaxToken) {
	var old, next []diffHighlightRow
	if v.pairs == nil {
		old, next = diffInlineHighlightRows(v.inline)
	} else {
		leftRows, rightRows := diffPairRows(v.pairs)
		old, next = diffHighlightRows(leftRows, true), diffHighlightRows(rightRows, false)
	}
	left = sources[0].project(ctx, lexer, old, v.leftOffset)
	right = sources[1].project(ctx, lexer, next, v.rightOffset)
	if v.pairs == nil {
		return mergeDiffTokens(left, right), nil, nil
	}
	return nil, left, right
}

// diffHighlightRow is one visible row of a diff layout: its 1-based line in
// the full text of its side, and its length in runes. Rows with no line of
// the side — fillers, fold markers and section bands — carry line 0.
type diffHighlightRow struct {
	line, length int
}

// diffHighlightRows converts diff rows for the projection: line is the
// row's old or next number as the side asks, length its text in runes.
func diffHighlightRows(rows []diffCodeRow, left bool) []diffHighlightRow {
	out := make([]diffHighlightRow, len(rows))
	for index, row := range rows {
		line := row.next
		if left {
			line = row.old
		}
		out[index] = diffHighlightRow{line: line, length: utf8.RuneCountInString(row.text)}
	}
	return out
}

// diffInlineHighlightRows selects a source for each unified row. Both maps
// account for the full width of every row in the shared text buffer.
func diffInlineHighlightRows(rows []diffCodeRow) ([]diffHighlightRow, []diffHighlightRow) {
	left, right := make([]diffHighlightRow, len(rows)), make([]diffHighlightRow, len(rows))
	for index, row := range rows {
		length := utf8.RuneCountInString(row.text)
		left[index].length, right[index].length = length, length
		if row.kind == '-' {
			left[index].line = row.old
		} else {
			right[index].line = row.next
		}
	}
	return left, right
}

// projectDiffTokens maps the syntax tokens of a side's source text onto the
// visible rows of its diff buffer, so the highlighting comes from the file
// as it really reads rather than from the aligned, folded diff text. Tokens
// are rune ranges of the full text; rows arrive in buffer order, and the
// returned ranges are rune ranges of the buffer. Rows whose line does not
// match the full text's length — a rebuilt text the patch disagrees with —
// take no tokens rather than shifting the rest.
func projectDiffTokens(tokens []syntaxToken, full string, rows []diffHighlightRow) []syntaxToken {
	if len(tokens) == 0 || len(rows) == 0 {
		return nil
	}
	lines := strings.Split(full, "\n")
	lineRunes := make([]int, len(lines))
	for index, text := range lines {
		lineRunes[index] = utf8.RuneCountInString(text)
	}
	var out []syntaxToken
	line, lineStart := 0, 0
	cursor := 0
	bufferStart := 0
	for _, row := range rows {
		rowStart := bufferStart
		bufferStart += row.length + 1
		target := row.line - 1
		if target < line {
			continue
		}
		if target >= len(lineRunes) {
			break
		}
		for line < target {
			lineStart += lineRunes[line] + 1
			line++
		}
		if lineRunes[target] != row.length {
			continue
		}
		lineEnd := lineStart + row.length
		for cursor < len(tokens) && tokens[cursor].End <= lineStart {
			cursor++
		}
		for index := cursor; index < len(tokens) && tokens[index].Start < lineEnd; index++ {
			token := tokens[index]
			from, to := max(token.Start, lineStart), min(token.End, lineEnd)
			if from < to {
				out = append(out, syntaxToken{Start: rowStart + from - lineStart, End: rowStart + to - lineStart, Type: token.Type})
			}
		}
	}
	return out
}

// mergeDiffTokens merges two token lists ordered by start, as the unified
// diff's rows draw tokens of the old and the new text into one buffer.
func mergeDiffTokens(a, b []syntaxToken) []syntaxToken {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	out := make([]syntaxToken, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if a[i].Start <= b[j].Start {
			out = append(out, a[i])
			i++
		} else {
			out = append(out, b[j])
			j++
		}
	}
	return append(append(out, a[i:]...), b[j:]...)
}
