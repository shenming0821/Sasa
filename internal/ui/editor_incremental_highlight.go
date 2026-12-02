package ui

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alecthomas/chroma/v2"
	native "github.com/egoist/mygo/ui"
)

type editorHighlightBaseline struct {
	buffer *native.TextBuffer
	path   string
	text   string
	tokens []syntaxToken
}

func (d *filePage) cancelEditorHighlight() {
	if d.highlightCancel != nil {
		d.highlightCancel()
	}
	if d.highlightVerification != nil {
		d.highlightVerification()
		d.highlightVerification = nil
	}
	d.highlightRepair = false
}

func (a *App) scheduleHighlightVerification(d *filePage, buffer *native.TextBuffer, version uint64, path string, height float32) {
	if d.highlightVerification != nil {
		d.highlightVerification()
	}
	ctx, cancel := a.projectContext(30 * time.Second)
	d.highlightVerification = cancel
	go func() {
		timer := time.NewTimer(180 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		a.update(func() {
			defer cancel()
			if ctx.Err() != nil {
				return
			}
			d.highlightVerification = nil
			if a.files[d.id] != d || d.path != path || d.buffer != buffer || buffer.Version() != version {
				return
			}
			d.highlightRepair = true
			a.requestHighlightAt(d, height)
		})
	}()
}

// Reuse tokens outside a bounded edit only when the lexer agrees with the
// old colors on both unchanged sides. The quiet pass checks hidden lexer state.
func incrementalEditorHighlight(ctx context.Context, lexer chroma.Lexer, previous editorHighlightBaseline, text string) ([]syntaxToken, bool) {
	if previous.text == text {
		return previous.tokens, true
	}
	oldLines, lines := strings.SplitAfter(previous.text, "\n"), strings.SplitAfter(text, "\n")
	start, prefixBytes := 0, 0
	for start < min(len(oldLines), len(lines)) && oldLines[start] == lines[start] {
		prefixBytes += len(lines[start])
		start++
	}
	oldEnd, end, suffixBytes := len(oldLines), len(lines), 0
	for oldEnd > start && end > start && oldLines[oldEnd-1] == lines[end-1] {
		suffixBytes += len(lines[end-1])
		oldEnd--
		end--
	}
	if end-start > 128 || oldEnd-start > 128 || ctx.Err() != nil {
		return nil, false
	}
	const contextLines = 32
	fromByte := prefixBytes
	for i := max(0, start-contextLines); i < start; i++ {
		fromByte -= len(lines[i])
	}
	tailBytes := suffixBytes
	for i := end; i < min(len(lines), end+contextLines); i++ {
		tailBytes -= len(lines[i])
	}
	toByte := len(text) - tailBytes
	if toByte-fromByte > 128<<10 {
		return nil, false
	}
	from := utf8.RuneCountInString(text[:fromByte])
	prefix := from + utf8.RuneCountInString(text[fromByte:prefixBytes])
	oldSuffix := utf8.RuneCountInString(previous.text[:len(previous.text)-suffixBytes])
	suffix := prefix + utf8.RuneCountInString(text[prefixBytes:len(text)-suffixBytes])
	tailRunes := utf8.RuneCountInString(text[len(text)-suffixBytes : toByte])
	oldTo, to := oldSuffix+tailRunes, suffix+tailRunes
	patch, overflow := collectHighlightText(ctx, lexer, text[fromByte:toByte], from, editorHighlightTokenLimit)
	shift := suffix - oldSuffix
	if overflow || ctx.Err() != nil ||
		!slices.Equal(editorTokenRange(previous.tokens, from, prefix, 0), editorTokenRange(patch, from, prefix, 0)) ||
		!slices.Equal(editorTokenRange(previous.tokens, oldSuffix, oldTo, shift), editorTokenRange(patch, suffix, to, 0)) {
		return nil, false
	}
	before := sort.Search(len(previous.tokens), func(i int) bool { return previous.tokens[i].End > from })
	after := sort.Search(len(previous.tokens), func(i int) bool { return previous.tokens[i].Start >= oldTo })
	if before < len(previous.tokens) && previous.tokens[before].Start < from ||
		after > 0 && previous.tokens[after-1].End > oldTo ||
		before+len(patch)+len(previous.tokens)-after > editorHighlightTokenLimit {
		return nil, false
	}
	tokens := make([]syntaxToken, 0, before+len(patch)+len(previous.tokens)-after)
	tokens = append(tokens, previous.tokens[:before]...)
	tokens = append(tokens, patch...)
	for _, token := range previous.tokens[after:] {
		token.Start += shift
		token.End += shift
		tokens = append(tokens, token)
	}
	return tokens, true
}

func editorTokenRange(tokens []syntaxToken, from, to, shift int) []syntaxToken {
	if from >= to {
		return nil
	}
	start := sort.Search(len(tokens), func(i int) bool { return tokens[i].End > from })
	var result []syntaxToken
	for _, token := range tokens[start:] {
		if token.Start >= to {
			break
		}
		token.Start = max(from, token.Start) + shift
		token.End = min(to, token.End) + shift
		result = append(result, token)
	}
	return result
}
