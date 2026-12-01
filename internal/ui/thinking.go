package ui

import (
	"math"
	"strings"
	"time"

	native "github.com/egoist/mygo/ui"
)

type thinkingKey struct{ sequence int }

// Only the current request's visible output ends the initial waiting indicator.
func (a *App) thinking() bool {
	if !a.State.Busy || a.State.Disconnected || a.State.Error != "" ||
		a.State.Phase == "正在停止" || a.State.Phase == "停止待确认" {
		return false
	}
	for i := len(a.State.Messages) - 1; i >= 0; i-- {
		m := a.State.Messages[i]
		if m.Role == "user" {
			if m.Delivery == "queued" {
				continue
			}
			return true
		}
		if m.Role == "tool" || m.Role == "interaction" || (m.Role == "assistant" && strings.TrimSpace(m.Text) != "") {
			return false
		}
	}
	return false
}

func (a *App) thinkingLabel() string {
	switch a.State.Phase {
	case "正在启动 Codex", "正在恢复 Codex 会话":
		return a.State.Phase
	default:
		return "正在思考"
	}
}

func (a *App) thinkingIndicator(c *native.Context, label string) {
	a.shimmerText(c, label, 15).AlignSelf(native.Start)
}

func (a *App) streamingReply() bool {
	if !a.State.Busy || a.State.Disconnected || a.State.Stopping() ||
		a.State.Error != "" || len(a.State.PendingInteractions()) != 0 {
		return false
	}
	for index := len(a.State.Messages) - 1; index >= 0; index-- {
		message := a.State.Messages[index]
		switch message.Role {
		case "user":
			if message.Delivery != "queued" {
				return false
			}
		case "tool", "interaction":
			return false
		case "assistant":
			if !message.ContextCompaction && strings.TrimSpace(message.Text) != "" {
				return !message.Done && (a.State.TurnID == "" || message.TurnID == "" || message.TurnID == a.State.TurnID)
			}
		}
	}
	return false
}

// shimmerText gives running process labels the same moving highlight as the
// waiting indicator; reduce motion keeps the plain muted text.
func (a *App) shimmerText(c *native.Context, label string, size float32) native.Element {
	t := c.Theme()
	base, highlight := shimmerColors(t)
	if c.Preferences().ReduceMotion || !a.mainWindowFocused() {
		return native.Text(c, label).FontSize(size).TextColor(base)
	}
	indicator := native.Box(c)
	const period = 1800 * time.Millisecond
	c.After(time.Second / 30)
	phase := float32(c.Now().UnixNano()%int64(period)) / float32(period)
	const halfWidth float32 = 18
	width, _ := c.MeasureText(0, native.Span{Text: label, Size: size})
	center := phase*(width+4*halfWidth) - 2*halfWidth
	var spans []native.Span
	var x float32
	for _, character := range label {
		glyph := string(character)
		advance, _ := c.MeasureText(0, native.Span{Text: glyph, Size: size})
		distance := float64((x + advance/2 - center) / halfWidth)
		strength := float32(0)
		if math.Abs(distance) < 1 {
			strength = float32((1 + math.Cos(math.Pi*distance)) / 2)
		}
		spans = append(spans, native.Span{Text: glyph, Color: base.Mix(highlight, strength)})
		x += advance
	}
	// One shaped text run keeps the animation on the theme's glyphs and baseline.
	indicator.Children(func() { native.RichText(c, spans...).FontSize(size).TextColor(base) })
	return indicator
}

func shimmerColors(t *native.Theme) (base, highlight native.Color) {
	return t.Background.Mix(t.TextMuted, 0.78), t.Background.Mix(t.Text, 0.9)
}
