package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/codex"
)

func TestThinkingFollowsCurrentRequest(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	a.State.ThreadID = "thread"
	a.State.Begin("first")
	tt := native.NewTester(a.view, 640, 480)
	check := func(want bool) {
		t.Helper()
		tt.Frame()
		if tt.HasText("正在思考") != want {
			t.Fatalf("thinking visibility: want %v, phase %q", want, a.State.Phase)
		}
	}
	event := func(method, params string) {
		a.State.Apply(codex.Event{Method: method, Params: json.RawMessage(params)})
	}
	check(true)
	event("item/started", `{"threadId":"thread","item":{"id":"reply","type":"agentMessage"}}`)
	check(true)
	event("item/agentMessage/delta", `{"threadId":"thread","itemId":"reply","delta":"你好"}`)
	check(false)
	event("turn/completed", `{"threadId":"thread","turn":{"id":"one","status":"completed"}}`)
	check(false)
	a.State.Begin("second")
	check(true)
	event("item/started", `{"threadId":"thread","item":{"id":"tool","type":"commandExecution","command":"pwd"}}`)
	check(false)
	event("turn/completed", `{"threadId":"thread","turn":{"id":"two","status":"completed"}}`)
	a.State.Begin("third")
	check(true)
	a.State.Phase = "正在停止"
	check(false)
	a.State.Phase = "正在执行"
	a.State.Error = "请求失败"
	check(false)
	event("sasa/disconnected", `{}`)
	check(false)
}

func TestThinkingShimmerAndReducedMotion(t *testing.T) {
	for _, dark := range []bool{false, true} {
		for _, reduce := range []bool{false, true} {
			t.Run(fmt.Sprintf("dark=%v/reduce=%v", dark, reduce), func(t *testing.T) {
				tt := native.NewTester(func(c *native.Context) {
					native.Column(c).Fill().Background(c.Theme().Background).Children(func() {
						(&App{}).thinkingIndicator(c, "正在思考")
					})
				}, 200, 60)
				tt.SetDark(dark)
				tt.SetPreferences(native.Preferences{ReduceMotion: reduce})
				before := append([]byte(nil), tt.Image().Pix...)
				changed := false
				for range 10 {
					tt.Advance(180 * time.Millisecond)
					if !bytes.Equal(before, tt.Image().Pix) {
						changed = true
						break
					}
				}
				if changed == reduce {
					t.Fatalf("shimmer changed=%v with reduced motion=%v", changed, reduce)
				}
			})
		}
	}
}

func TestShimmerFrameRateFollowsWindowFocus(t *testing.T) {
	for _, name := range []string{"正在思考", "正在执行命令"} {
		t.Run(name, func(t *testing.T) {
			focused := true
			a := &App{settingsState: settingsState{windowFocused: func() bool { return focused }}}
			frames := 0
			tt := native.NewTester(func(c *native.Context) {
				frames++
				if name == "正在思考" {
					a.thinkingIndicator(c, "正在思考")
				} else {
					a.processDisclosure(c, name, name, nil, nil, true, nil, nil)
				}
			}, 240, 60)

			frames = 0
			tt.Advance(time.Second)
			if frames < 29 || frames > 30 {
				t.Fatalf("focused window rendered %d frames in one second, want about 30", frames)
			}

			focused = false
			tt.Frame()
			frames = 0
			tt.Advance(2 * time.Second)
			if frames != 0 || !tt.HasText(name) {
				t.Fatalf("unfocused window rendered %d frames, status visible=%v", frames, tt.HasText(name))
			}

			focused = true
			tt.Frame()
			frames = 0
			tt.Advance(time.Second)
			if frames < 29 || frames > 30 {
				t.Fatalf("refocused window rendered %d frames in one second, want about 30", frames)
			}
		})
	}
}

func TestThinkingShimmerContrastIsVisible(t *testing.T) {
	for _, dark := range []bool{false, true} {
		t.Run(fmt.Sprintf("dark=%v", dark), func(t *testing.T) {
			theme := native.LightTheme()
			if dark {
				theme = native.DarkTheme()
			}
			base, highlight := shimmerColors(theme)
			oldBase := theme.Background.Mix(theme.TextMuted, 0.65)
			oldHighlight := theme.Background.Mix(theme.TextMuted, 0.82)
			visible := contrast(base, highlight)
			previous := contrast(oldBase, oldHighlight)
			if visible < previous*2 {
				t.Fatalf("shimmer contrast %.2f did not clearly exceed previous %.2f", visible, previous)
			}
			if contrast(base, theme.Background) < 2 {
				t.Fatalf("shimmer base contrast %.2f is too faint on %v", contrast(base, theme.Background), theme.Background)
			}
		})
	}
}

func TestThinkingAnimationStaysInsideSingleTextGlyphs(t *testing.T) {
	for _, dark := range []bool{false, true} {
		t.Run(fmt.Sprintf("dark=%v", dark), func(t *testing.T) {
			reference := native.NewTester(func(c *native.Context) {
				applyFontTheme(c)
				native.Column(c).Fill().Background(c.Theme().Background).Children(func() {
					base, _ := shimmerColors(c.Theme())
					native.Text(c, "正在思考").FontSize(15).TextColor(base).AlignSelf(native.Start)
				})
			}, 200, 60)
			reference.SetDark(dark)
			animated := native.NewTester(func(c *native.Context) {
				applyFontTheme(c)
				native.Column(c).Fill().Background(c.Theme().Background).Children(func() {
					(&App{}).thinkingIndicator(c, "正在思考")
				})
			}, 200, 60)
			animated.SetDark(dark)
			mask := reference.Image()
			background := mask.RGBAAt(199, 59)
			for frame := 0; frame < 10; frame++ {
				animated.Advance(180 * time.Millisecond)
				got := animated.Image()
				if output := os.Getenv("SASA_THINKING_SCREENSHOT"); output != "" && frame == 0 && !dark {
					for suffix, img := range map[string]*image.RGBA{"-reference.png": mask, "-animated.png": got} {
						f, err := os.Create(output + suffix)
						if err != nil {
							t.Fatal(err)
						}
						if err := png.Encode(f, img); err != nil {
							t.Fatal(err)
						}
						f.Close()
					}
				}
				for y := 0; y < got.Bounds().Dy(); y++ {
					for x := 0; x < got.Bounds().Dx(); x++ {
						pixel := got.RGBAAt(x, y)
						// Ignore faint raster rounding at glyph edges when colors differ.
						contrast := max(math.Abs(float64(pixel.R)-float64(background.R)), math.Abs(float64(pixel.G)-float64(background.G)), math.Abs(float64(pixel.B)-float64(background.B)))
						if mask.RGBAAt(x, y) == background && contrast > 16 {
							t.Fatalf("animation paints outside the single text glyphs at frame %d, pixel %d,%d: got %v, background %v", frame, x, y, got.RGBAAt(x, y), background)
						}
					}
				}
			}
		})
	}
}
