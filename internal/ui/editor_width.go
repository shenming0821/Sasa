package ui

import (
	"context"
	"strings"
	"time"

	native "github.com/egoist/mygo/ui"
)

type editorWidthCache struct {
	font  native.Font
	lines map[string]float32
	bytes int
}

type editorWidthRequest struct {
	buffer  *native.TextBuffer
	version uint64
	family  string
	cancel  context.CancelFunc
}

func (d *filePage) cancelEditorWidth() {
	if request := d.widthRequest; request != nil && request.cancel != nil {
		request.cancel()
	}
	d.widthRequest = nil
}

func (a *App) requestEditorWidth(d *filePage, buffer *native.TextBuffer, snapshot native.TextSnapshot) {
	family := a.codeFontFamily()
	if request := d.widthRequest; request != nil && request.buffer == buffer && request.version == snapshot.Version() &&
		request.family == family && (request.cancel != nil || d.contentWidth > 0) {
		return
	}
	d.cancelEditorWidth()
	ctx, cancel := a.projectContext(30 * time.Second)
	request := &editorWidthRequest{buffer: buffer, version: snapshot.Version(), family: family, cancel: cancel}
	d.widthRequest = request
	previous := d.widthCache
	pairs, isDiff := d.gitPairs, d.gitReview != nil
	if a.widthWorkers == nil {
		a.widthWorkers = make(chan struct{}, 1)
	}
	a.runEditorWorker(ctx, a.widthWorkers, func() {
		defer cancel()
		var width, leftWidth, rightWidth float32
		var cache editorWidthCache
		if ctx.Err() == nil {
			width, cache = measureEditorWidth(ctx, snapshot.String(), native.Font{Family: family, Size: 13}, 90, previous)
			if isDiff && ctx.Err() == nil {
				left, right := diffPairText(pairs)
				font := native.Font{Family: family, Size: 12}
				leftWidth, _ = measureEditorWidth(ctx, left, font, 76, editorWidthCache{})
				rightWidth, _ = measureEditorWidth(ctx, right, font, 76, editorWidthCache{})
			}
		}
		select {
		case <-a.shutdown:
			return
		default:
		}
		a.updateView(func() {
			if d.widthRequest != request {
				return
			}
			request.cancel = nil
			if width == 0 || a.files[d.id] != d || d.buffer != buffer ||
				buffer.Version() != snapshot.Version() || a.codeFontFamily() != family {
				d.widthRequest = nil
				return
			}
			d.contentWidth, d.gitLeftWidth, d.gitRightWidth = width, leftWidth, rightWidth
			d.widthCache = cache
		})
	})
}

func measureEditorWidth(ctx context.Context, text string, font native.Font, padding float32, previous editorWidthCache) (float32, editorWidthCache) {
	if previous.font != font {
		previous = editorWidthCache{}
	}
	cache := editorWidthCache{font: font, lines: make(map[string]float32)}
	var width float32
	for line := range strings.SplitSeq(text, "\n") {
		if ctx.Err() != nil {
			return 0, editorWidthCache{}
		}
		lineWidth, ok := cache.lines[line]
		if !ok {
			lineWidth, ok = previous.lines[line]
			if !ok {
				// Match the renderer for fallback glyphs, tabs and trailing space.
				lineWidth, _ = native.ShapeText(line, font, 0).Size()
			}
			if len(cache.lines) < 32_768 && cache.bytes+len(line)+48 <= 4<<20 {
				cache.lines[strings.Clone(line)] = lineWidth
				cache.bytes += len(line) + 48
			}
		}
		width = max(width, lineWidth)
	}
	return width + padding, cache
}
