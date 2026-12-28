package ui

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/app"
	gitview "github.com/shenming0821/Sasa/internal/git"
)

func TestMessageCodeDragCopiesBeyondViewport(t *testing.T) {
	a, _, _ := p4App(t)
	code := strings.Repeat("0123456789", 500)
	message := &app.Message{ID: "code", Role: "assistant", Text: "```text\n" + code + "\n```"}
	tt := native.NewTester(func(c *native.Context) {
		native.Column(c).Fill().Selectable().Children(func() { a.messageMarkdown(c, message) })
	}, 400, 150)
	block, ok := tt.Find("Code, text")
	if !ok {
		t.Fatal("missing message code block")
	}
	y := block.Y + block.H - 20
	tt.Press(30, y)
	tt.Move(410, y)
	tt.Advance(350 * time.Millisecond)
	tt.Release(410, y)
	tt.Command("copy")
	selection := tt.Clipboard()
	if len(selection) < 80 || !strings.Contains(code, selection) {
		t.Fatalf("expected copied code to extend beyond one viewport, got %d characters", len(selection))
	}
}

func TestCodeSelectionScrollsHorizontallyWhileHeld(t *testing.T) {
	line := strings.Repeat("select this code ", 180)
	for _, mode := range []string{"file", "inline", "split-left", "split-right"} {
		t.Run(mode, func(t *testing.T) {
			a, queue, d := highlightFixture(t, line)
			split := strings.HasPrefix(mode, "split")
			if mode != "file" {
				d.kind, d.gitSplit = "diff", split
				patch := "@@ -1 +1 @@\n-" + line + "\n+" + line + " changed\n"
				review := gitview.ParsePatch(patch)
				a.gitSetDiffText(d, patch, &review)
			}
			tt := native.NewTester(func(c *native.Context) {
				native.Row(c).Fill().Children(func() { a.fileView(c, d, false, false) })
			}, 1000, 420)
			p4Wait(t, tt, queue, func() bool { return d.contentWidth > 0 && !d.highlighting })
			label, h, anchor, caret := "文件内容 "+d.path, &d.hscroll, &d.anchor, &d.caret
			if mode == "split-left" {
				label, h, anchor, caret = "差异 原版本", &d.gitLeftHScroll, &d.gitSplitAnchor[0], &d.gitSplitCaret[0]
			} else if mode == "split-right" {
				label, h, anchor, caret = "差异 新版本", &d.gitRightHScroll, &d.gitSplitAnchor[1], &d.gitSplitCaret[1]
			}
			r, ok := tt.Find(label)
			if !ok || h.MaxX <= 0 {
				t.Fatal("expected a horizontally scrollable text area", label)
			}
			y := r.Y + 16
			if mode != "file" {
				y += 20 // below the hunk header
			}
			tt.Press(r.X+120, y)
			start := *anchor
			tt.Move(r.X+r.W+20, y)
			x, end := h.X, *caret
			tt.Advance(200 * time.Millisecond)
			if h.X <= x || *caret <= end || *anchor != start {
				t.Fatalf("held right edge: scroll %v -> %v, selection %d:%d -> %d:%d", x, h.X, start, end, *anchor, *caret)
			}
			tt.Move(r.X+r.W/2, y)
			x = h.X
			tt.Advance(100 * time.Millisecond)
			if h.X != x {
				t.Fatal("scroll continued inside viewport")
			}
			tt.Move(r.X-20, y)
			tt.Advance(100 * time.Millisecond)
			if h.X >= x || *anchor != start || *caret >= end {
				t.Fatalf("held left edge: scroll %v -> %v, selection %d:%d", x, h.X, *anchor, *caret)
			}
			tt.Release(r.X-20, y)
			x = h.X
			tt.Advance(200 * time.Millisecond)
			if h.X != x || split && d.gitRightHScroll.X != d.gitLeftHScroll.X {
				t.Fatal("drag scrolled after release or left the panes out of sync")
			}
		})
	}
}

func TestSplitDiffSharedScrollAndGaps(t *testing.T) {
	a, q, root := p4App(t)
	var patch, source strings.Builder
	for n := 1; n <= 110; n++ {
		line := fmt.Sprintf("line %d", n)
		if n%13 == 9 {
			fmt.Fprintf(&patch, "@@ -%d +%d @@\n-%s\n+%s\n", n, n, line, strings.Repeat("long line ", 40))
		}
		fmt.Fprintln(&source, line)
	}
	d := &filePage{id: "scroll", root: root, path: root + "/scroll.txt", kind: "diff", gitDiffState: gitDiffState{gitSplit: true}}
	load := func(text string) {
		review := gitview.ParsePatch(text)
		review.Entry.Path = "scroll.txt"
		review.BeforeKnown, review.BeforeText = true, source.String()
		a.gitSetDiffText(d, text, &review)
	}
	load(patch.String())
	a.files = map[string]*filePage{d.id: d}
	tt := native.NewTester(func(c *native.Context) {
		native.Row(c).Fill().Children(func() { a.fileView(c, d, false, false) })
	}, 1000, 440)
	wait := func() {
		p4Wait(t, tt, q, func() bool { return !d.highlighting && d.contentWidth > 0 })
	}
	wait()
	check := func(x, y float32) {
		t.Helper()
		tt.Frame()
		if d.gitLeftHScroll.X != x || d.gitRightHScroll.X != x || d.gitLeftScroll.Y != y || d.gitRightScroll.Y != y {
			t.Fatalf("want both at (%v,%v), left (%v,%v), right (%v,%v)", x, y, d.gitLeftHScroll.X, d.gitLeftScroll.Y, d.gitRightHScroll.X, d.gitRightScroll.Y)
		}
	}
	gap := func() native.Rect {
		t.Helper()
		r, ok := tt.Find("显示 6 行未更改的内容")
		if !ok || r.X != 0 || r.W != 1000 {
			t.Fatalf("gap moved out of the viewport: %+v", r)
		}
		return r
	}
	// Only the new version has long lines. Both panes share its range.
	y := gap().Y - 30
	tt.Scroll(220, y, 120, 1)
	check(120, 1)
	tt.Scroll(760, y, 80, -1)
	check(200, 0)
	tt.Scroll(760, gap().Y+10, 1000, 0)
	check(1200, 0)
	tt.Scroll(220, gap().Y+10, -1200, 0)
	check(0, 0)
	tt.Scroll(500, y, 80, 0)
	check(80, 0)
	tt.Scroll(760, y, -80, 0)
	check(0, 0)

	// Put the next gap across the scrollbar. Dragging either thumb
	// must scroll the text without opening the gap.
	tt.Scroll(220, y, 0, 35)
	for _, x := range []float32{35, 555} {
		tt.Move(x, 435)
		tt.Press(x, 435)
		tt.Move(x+70, 435)
		tt.Release(x+70, 435)
		tt.Frame()
		if len(d.gitOpenFolds) != 0 || d.gitLeftHScroll.X <= 0 {
			t.Fatalf("drag at %v opened a gap or missed the thumb", x)
		}
		check(d.gitLeftHScroll.X, 35)
		tt.Scroll(x, y, -10000, 0)
		check(0, 35)
	}
	tt.Scroll(760, y, 180, 0)
	tt.ClickAt(760, gap().Y+10)
	wait()
	if len(d.gitOpenFolds) != 1 {
		t.Fatal("gap did not open")
	}
	check(180, 35)
	load(strings.ReplaceAll(patch.String(), "long line", "long text"))
	wait()
	check(180, 35)
	load(strings.ReplaceAll(patch.String(), strings.Repeat("long line ", 40), "short"))
	wait()
	check(0, 35)
}

func TestEditorVerticalScrollbarStaysAtViewportEdge(t *testing.T) {
	long := strings.Repeat("wide ", 90)
	for _, mode := range []string{"file", "inline", "split"} {
		t.Run(mode, func(t *testing.T) {
			text := long + "\n" + strings.Repeat("short\n", 100)
			a, queue, d := highlightFixture(t, text)
			if mode != "file" {
				d.kind, d.gitSplit = "diff", mode == "split"
				patch := "@@ -1,101 +1,101 @@\n-" + long + "\n" + strings.Repeat("-old\n", 100) +
					"+" + long + "\n" + strings.Repeat("+new\n", 100)
				review := gitview.ParsePatch(patch)
				a.gitSetDiffText(d, patch, &review)
			}
			tt := native.NewTester(func(c *native.Context) {
				native.Row(c).Fill().Children(func() { a.fileView(c, d, false, false) })
			}, 1000, 440)
			p4Wait(t, tt, queue, func() bool { return d.contentWidth > 0 && !d.highlighting })

			type pane struct {
				label string
				h, v  *native.ScrollState
			}
			panes := []pane{{"文件内容 " + d.path, &d.hscroll, &d.scroll}}
			if mode == "split" {
				panes = []pane{{"差异 原版本", &d.gitLeftHScroll, &d.gitLeftScroll}, {"差异 新版本", &d.gitRightHScroll, &d.gitRightScroll}}
			}
			for _, side := range panes {
				r, ok := tt.Find(side.label)
				if !ok || side.h.MaxX <= 0 || side.v.MaxY <= 0 {
					t.Fatalf("expected overflow on both axes in %s", side.label)
				}
				x, y := r.X+r.W-6, r.Y+10
				for _, fraction := range []float32{0, .5, 1} {
					side.h.X = fraction * side.h.MaxX
					d.scroll.Y, d.gitSplitY, d.gitLeftScroll.Y, d.gitRightScroll.Y = 0, 0, 0, 0
					tt.Move(0, 0)
					tt.Frame()
					background := tt.Image().RGBAAt(int(x), int(y))
					tt.Move(x, y)
					tt.Frame()
					if tt.Image().RGBAAt(int(x), int(y)) == background {
						t.Fatalf("%s at horizontal position %.0f%%: missing thumb at viewport edge", side.label, fraction*100)
					}
					beforeX := side.h.X
					tt.Press(x, y)
					tt.Move(x, y+80)
					tt.Release(x, y+80)
					tt.Frame()
					if side.v.Y <= 0 || side.h.X != beforeX {
						t.Fatalf("%s: vertical drag moved (%v, 0) to (%v, %v)", side.label, beforeX, side.h.X, side.v.Y)
					}
					if mode == "split" && d.gitLeftScroll.Y != d.gitRightScroll.Y {
						t.Fatal("vertical drag did not scroll both panes together")
					}
				}
				// At the rightmost position the horizontal thumb occupies the corner.
				bottom, beforeY := r.Y+r.H-6, side.v.Y
				tt.Move(x, bottom)
				tt.Press(x, bottom)
				tt.Move(x-80, bottom)
				tt.Release(x-80, bottom)
				tt.Frame()
				if side.h.X >= side.h.MaxX || side.v.Y != beforeY {
					t.Fatalf("%s: dragging the bottom corner did not scroll only horizontally", side.label)
				}
			}
		})
	}
}

func TestDiffHorizontalEndRevealsWholeLine(t *testing.T) {
	for _, split := range []bool{false, true} {
		for _, text := range []string{
			strings.Repeat("中文宽字符", 100) + "END",
			strings.Repeat("\t中文 mixed ", 60) + "END    ",
			strings.Repeat("emoji 😀 全角Ｗ ", 60) + "END",
		} {
			t.Run(fmt.Sprintf("split=%v/%s", split, text[:6]), func(t *testing.T) {
				a, q, root := p4App(t)
				patch := "diff --git a/file b/file\n--- a/file\n+++ b/file\n@@ -1 +1 @@\n-" + text + "\n+" + text + " new\n"
				review := gitview.ParsePatch(patch)
				d := &filePage{id: "diff", root: root, path: root + "/file", kind: "diff", compare: "更改",
					gitDiffState: gitDiffState{gitSplit: split}}
				a.gitSetDiffText(d, patch, &review)
				a.files = map[string]*filePage{d.id: d}
				tt := native.NewTester(func(c *native.Context) {
					native.Row(c).Fill().Children(func() { a.fileView(c, d, false, false) })
				}, 1000, 600)
				p4Wait(t, tt, q, func() bool { return d.contentWidth > 0 && !d.highlighting })
				sides := []struct {
					label, line       string
					scroll            *native.ScrollState
					size, left, right float32
				}{{"文件内容 " + d.path, text + " new", &d.hscroll, 13, 58, 24}}
				if split {
					sides = []struct {
						label, line       string
						scroll            *native.ScrollState
						size, left, right float32
					}{
						{"差异 原版本", text, &d.gitLeftHScroll, 12, 58, 10},
						{"差异 新版本", text + " new", &d.gitRightHScroll, 12, 58, 10},
					}
				}
				for _, side := range sides {
					side.scroll.X = math.MaxFloat32
					tt.Frame()
					viewport, _ := tt.Find(side.label)
					actual, _ := native.ShapeText(side.line, native.Font{Family: codeFont, Size: side.size}, 0).Size()
					end := side.left + actual - side.scroll.X
					if side.scroll.X != side.scroll.MaxX || end > viewport.W-side.right+.5 {
						t.Fatalf("line end still clipped at maximum scroll: end=%v viewport=%v scroll=%v", end, viewport, *side.scroll)
					}
				}
			})
		}
	}
}

func TestDiffContentFillsViewportAndScrollsHorizontally(t *testing.T) {
	for _, split := range []bool{false, true} {
		for _, width := range []int{480, 1000, 1800} {
			for _, long := range []bool{false, true} {
				t.Run(fmt.Sprintf("split=%v/width=%d/long=%v", split, width, long), func(t *testing.T) {
					a, q, root := p4App(t)
					text := "short"
					if long {
						text = strings.Repeat("wide ", 100)
					}
					patch := "diff --git a/file b/file\n--- a/file\n+++ b/file\n@@ -1 +1 @@\n-old\n+" + text + "\n"
					review := gitview.ParsePatch(patch)
					d := &filePage{id: "diff", root: root, path: root + "/file", kind: "diff", compare: "更改",
						gitDiffState: gitDiffState{gitReview: &review, gitSplit: split}}
					a.gitSetDiffText(d, patch, &review)
					a.files = map[string]*filePage{d.id: d}
					tt := native.NewTester(func(c *native.Context) {
						native.Row(c).Fill().Children(func() { a.fileView(c, d, false, false) })
					}, width, 600)
					p4Wait(t, tt, q, func() bool { return d.contentWidth > 0 && !d.highlighting })
					label := "文件内容 " + d.path
					paneWidth := float32(width)
					scroll := &d.hscroll
					if split && width >= 520 {
						label = "差异 新版本"
						paneWidth = (float32(width) - diffMidW) / 2
						scroll = &d.gitRightHScroll
					}
					r, ok := tt.Find(label)
					if !ok || r.W < paneWidth-1 {
						t.Fatal("diff content does not fill viewport", r, paneWidth)
					}
					if !long && r.W > paneWidth+1 {
						t.Fatal("short diff creates unnecessary horizontal overflow", r, paneWidth)
					}
					if !long && scroll.MaxX != 0 {
						t.Fatal("short diff should not scroll horizontally", *scroll)
					}
					if long {
						tt.Scroll(float32(width)-40, r.Y+40, 180, 0)
						tt.Frame()
						if scroll.X <= 0 || scroll.MaxX <= 0 {
							t.Fatal("long diff did not scroll horizontally", *scroll)
						}
						// A visible thumb at the bottom must accept dragging.
						scroll.X = 0
						tt.Frame()
						tt.Move(float32(width)-paneWidth+15, r.Y+r.H-4)
						tt.Press(float32(width)-paneWidth+15, r.Y+r.H-4)
						tt.Move(float32(width)-30, r.Y+r.H-4)
						tt.Release(float32(width)-30, r.Y+r.H-4)
						tt.Frame()
						if scroll.X < scroll.MaxX/2 {
							t.Fatal("horizontal scrollbar thumb did not drag", *scroll)
						}
						shortPatch := strings.Replace(patch, text, "short", 1)
						shortReview := gitview.ParsePatch(shortPatch)
						a.gitSetDiffText(d, shortPatch, &shortReview)
						p4Wait(t, tt, q, func() bool { return d.contentWidth > 0 && !d.highlighting })
						if scroll.MaxX != 0 || scroll.X != 0 {
							t.Fatal("refreshing with short lines retained horizontal overflow", *scroll)
						}
					}
				})
			}
		}
	}
}

func TestDiffGutterStaysOverScrolledText(t *testing.T) {
	for _, split := range []bool{false, true} {
		t.Run(fmt.Sprint("split=", split), func(t *testing.T) {
			a, queue, root := p4App(t)
			long := strings.Repeat("wide ", 40) + "end"
			patch := "@@ -1,3 +1,3 @@\n same first\n same second\n-old " + long + "\n+new " + long + "\n"
			review := gitview.ParsePatch(patch)
			review.Entry.Path = "sample.txt"
			review.BeforeText = "same first\nsame second\nold " + long + "\n"
			review.BeforeKnown = true
			d := &filePage{id: "commit", root: root, path: filepath.Join(root, "sample.txt"), kind: "diff",
				gitDiffState: gitDiffState{gitCommit: "abc1234", gitSplit: split}}
			a.gitSetDiffText(d, patch, &review)
			a.files = map[string]*filePage{d.id: d}
			tester := native.NewTester(func(c *native.Context) {
				native.Row(c).Fill().Children(func() { a.fileView(c, d, false, false) })
			}, 1100, 400)
			p4Wait(t, tester, queue, func() bool { return !d.highlighting && d.contentWidth > 0 })
			label, padding, inset, scroll := "文件内容 "+d.path, float32(8), diffTextX, &d.hscroll
			if split {
				label, padding, inset, scroll = "差异 原版本", 6, diffSideTextX, &d.gitLeftHScroll
			}
			area, ok := tester.Find(label)
			if !ok {
				t.Fatalf("missing diff area %q", label)
			}
			// The ink map of the gutter on the deleted line's row: the
			// rail, the number's digits and the '-' mark. Whatever the
			// horizontal scroll, the text passing under it must never add
			// ink inside it, as Mayoi's gutter stays in place.
			inkMap := func() string {
				y := int(area.Y + padding + 3*20 + 10)
				bg := tester.Image().RGBAAt(int(area.X+5), y)
				var ink strings.Builder
				for x := int(area.X); x < int(area.X)+int(inset)+10; x++ {
					if tester.Image().RGBAAt(x, y) != bg {
						ink.WriteByte('#')
					} else {
						ink.WriteByte('.')
					}
				}
				return ink.String()
			}
			before := inkMap()
			scroll.X = 150
			tester.Frame()
			after := inkMap()
			// No ink may appear inside the gutter beyond what the number
			// and its mark drew before the scroll, past their reach.
			for x := 44; x < int(inset)-8 && x < len(after); x++ {
				if after[x] == '#' && (x >= len(before) || before[x] != '#') {
					t.Fatalf("scrolled text bled into the gutter at x+%d:\nbefore %s\nafter  %s", x, before, after)
				}
			}
		})
	}
}
