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
	buffer         *native.TextBuffer
	path, language string
	text           string
	tokens         []syntaxToken
}

// Keep existing colors aligned with committed text while the lexer is pending.
// The painted ranges are provisional. The lexer baseline stays immutable.
func (d *filePage) rebaseEditorHighlight(next native.TextSnapshot) {
	previous := d.highlightPaintSnapshot
	if previous == next {
		return
	}
	d.highlightPaintSnapshot = next
	window := &d.highlightWindow
	if len(d.highlights)+len(window.startTokens)+len(window.endTokens) == 0 {
		return
	}
	prefix := editorCommonRunes(previous, next, 0, false)
	suffix := editorCommonRunes(previous, next, prefix, true)
	oldEnd, newEnd := previous.Len()-suffix, next.Len()-suffix
	d.highlights = rebaseSyntaxTokens(d.highlights, prefix, oldEnd, newEnd)
	window.startTokens = rebaseSyntaxTokens(window.startTokens, prefix, oldEnd, newEnd)
	window.endTokens = rebaseSyntaxTokens(window.endTokens, prefix, oldEnd, newEnd)
}

// Compare rune-aligned blocks so a small edit does not materialize both files.
func editorCommonRunes(old, next native.TextSnapshot, prefix int, reverse bool) int {
	limit := min(old.Len(), next.Len()) - prefix
	for matched := 0; matched < limit; {
		size := min(4096, limit-matched)
		a, b := matched, matched
		if reverse {
			a, b = old.Len()-matched-size, next.Len()-matched-size
		}
		left, right := old.Slice(a, a+size), next.Slice(b, b+size)
		if left == right {
			matched += size
			continue
		}
		decode := utf8.DecodeRuneInString
		if reverse {
			decode = utf8.DecodeLastRuneInString
		}
		for {
			lr, ln := decode(left)
			rr, rn := decode(right)
			if lr != rr || ln != rn {
				return matched
			}
			matched++
			if reverse {
				left, right = left[:len(left)-ln], right[:len(right)-rn]
			} else {
				left, right = left[ln:], right[rn:]
			}
		}
	}
	return limit
}

func rebaseSyntaxTokens(tokens []syntaxToken, start, oldEnd, newEnd int) []syntaxToken {
	if oldEnd == start && newEnd == start || len(tokens) == 0 {
		return tokens
	}
	shift := newEnd - oldEnd
	result := make([]syntaxToken, 0, len(tokens))
	for _, token := range tokens {
		switch {
		case token.End <= start:
		case token.Start >= oldEnd:
			token.Start += shift
			token.End += shift
		case token.Start < start && token.End > oldEnd:
			// Typing within one token preserves its color until re-lexing.
			token.End += shift
		case token.Start < start:
			token.End = start
		case token.End > oldEnd:
			token.Start = newEnd
			token.End += shift
		default:
			continue
		}
		result = append(result, token)
	}
	return result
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

func (a *App) scheduleHighlightVerification(d *filePage, buffer *native.TextBuffer, version uint64, path, language string, height float32) {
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
			if a.files[d.id] != d || d.path != path || d.language != language || d.buffer != buffer || buffer.Version() != version {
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
