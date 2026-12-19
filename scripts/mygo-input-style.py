"""Build with an isolated copy of pinned MyGo input and accessibility fixes."""

import hashlib
import json
import pathlib
import shutil
import subprocess
import sys
import tempfile


def main():
    toolchain, command, *args = sys.argv[1:]
    module = json.loads(subprocess.check_output(
        [toolchain, "list", "-m", "-json", "github.com/egoist/mygo"], text=True
    ))
    if module["Version"] != "v0.6.3-0.20261022014156-976f17c9391f":
        raise SystemExit("Review the MyGo input paint patch before changing MyGo versions.")
    if "Replace" in module:
        raise SystemExit("Review the MyGo input paint patch before using a module replacement.")
    if "Dir" not in module:
        module = json.loads(subprocess.check_output(
            [toolchain, "mod", "download", "-json", module["Path"] + "@" + module["Version"]],
            text=True,
        ))
    root = pathlib.Path(__file__).resolve().parent.parent
    source = pathlib.Path(module["Dir"])
    edits = {
        # Repeatedly scanning every stop for each grapheme stalls native input
        # on long lines. Index existing stops without changing their order.
        "internal/text/caret.go": [
            (
                "// Keep trimmed spaces and empty lines navigable too.\n\tcarets := line.lineCarets()",
                """// Keep trimmed spaces and empty lines navigable too.
	carets := line.lineCarets()
	covered := make([]bool, len(carets))
	for _, stop := range stops {
		if i := stop.position.Index - line.Start; i >= 0 && i < len(covered) {
			covered[i] = true
		}
	}""",
            ),
            (
                "if !slices.ContainsFunc(stops, func(s caretStop) bool { return s.position.Index == at }) {",
                "if !covered[at-line.Start] {",
            ),
        ],
        "ui/theme.go": [
            ("	TextMuted Color\n", "	TextMuted Color\n	Caret     Color\n"),
        ],
        "ui/editor_layout.go": [
            (
                "p.textLayout(pl, e.x+e.contentX(), oy, t.TextMuted, ts, nil)",
                """placeholderColor := t.TextMuted.Alpha(0.4)
        if t.Dark {
            placeholderColor = t.TextMuted.Alpha(0.65)
        }
        p.textLayout(pl, e.x+e.contentX(), oy, placeholderColor, ts, nil)""",
            ),
        ],
        "ui/textarea.go": [],
    }
    for name in ("ui/editor_layout.go", "ui/textarea.go"):
        edits[name].extend([
            ("op.Rect.W = max(round(p.scale), 1)",
             "op.Rect.W = max(round(2*p.scale), 1)"),
            ("Color: t.Accent.scene(), Wide: p.wide(t.Accent, Color{}, Color{})",
             "Color: caretColor.scene(), Wide: p.wide(caretColor, Color{}, Color{})"),
            ("\t\tif (phase/blink)%2 == 0 {\n",
             "\t\tif (phase/blink)%2 == 0 {\n"
             "\t\t\tcaretColor := t.Caret\n"
             "\t\t\tif caretColor == (Color{}) {\n"
             "\t\t\t\tcaretColor = ts.color\n"
             "\t\t\t}\n"),
        ])
    # Let multiline inputs handle Cmd+Enter through the editor's normal insertion,
    # preserving the selection, caret, undo history and native IME routing.
    edits["ui/editor_navigation.go"] = [(
        "case KeyEnter:\n\t\treturn m == 0",
        "case KeyEnter:\n\t\treturn m == 0 || (ed.multiline && k.mods == Cmd)",
    )]
    edits["ui/textinput.go"] = [(
        "// Lines makes a text area",
        """// InsertTab inserts a literal tab at the current selection when the focused
// editor accepts it. Let the platform handle the key during composition.
func (k TextKey) InsertTab() bool {
	ed := k.valid()
	if k.Key != KeyTab || k.Mods != 0 || !ed.multiline || ed.readOnly || ed.compositionActive || ed.compose != "" {
		return false
	}
	ed.insert("\\t")
	ed.client.publish()
	return true
}

// Lines makes a text area""",
    )]
    # Repositioning inside an already focused editor starts a visible caret
    # phase too; focus changes alone do not cover repeated pointer clicks.
    edits["ui/input.go"] = [(
        "\tif target.editor != nil {\n\t\ttarget.editor.pressMods = mods",
        "\tif target.editor != nil {\n"
        "\t\tif button == 0 && target.editor.laidOut() {\n"
        "\t\t\trt.blinkStart = rt.now()\n"
        "\t\t}\n"
        "\t\ttarget.editor.pressMods = mods",
    )]
    # A wide editor scrolls vertically inside a horizontal viewport. Position
    # its overlay on the visible edge using this frame's layout. The painter,
    # pointer hit testing and thumb dragging all use the committed insets.
    edits["ui/runtime.go"] = [(
        "s.barInset = e.barInset",
        """s.barInset = e.barInset
		p := e.parent
		if p != nil && p.flags&flagScrollX != 0 && e.flags&flagScrollY != 0 && e.flags&flagScrollX == 0 && p.contentW > float64(p.w)+0.5 {
			s.barInset[1] += max(0, e.x+e.w-(p.x+p.w))
			s.barInset[3] += max(0, p.x-e.x)
			// Leave the bottom corner to the horizontal track.
			trackTop := p.y + p.h - p.barInset[2] - rt.c.theme.scrollbarWidth() - 6
			s.barInset[2] = max(s.barInset[2], e.y+e.h-trackTop)
		}""",
    )]
    edits["ui/paint.go"] = [(
        "scrollBars(Rect{e.x, e.y, e.w, e.h}, e.barInset,",
        "scrollBars(Rect{e.x, e.y, e.w, e.h}, st.barInset,",
    )]
    # A text area's drag updates its caret in content coordinates. Scroll the
    # enclosing horizontal viewport once per frame while the press is captured.
    edits["ui/textselection.go"] = [(
        "// scrollTextSelection follows a drag",
        """func (rt *engine) scrollTextSelectionHorizontally() {
	pressed := rt.pressed
	if pressed == nil || rt.pressButton != 0 {
		return
	}
	if !rt.selection.dragging && (pressed.editor == nil || !pressed.editor.dragging) {
		return
	}
	// AppKit can send mouseExited before the first captured drag event.
	// In that case the incremental drag tracker skipped that first move.
	dx, dy := rt.pointerX-pressed.drag.ox, rt.pointerY-pressed.drag.oy
	if !pressed.drag.far && dx*dx+dy*dy < dragStart*dragStart {
		return
	}
	for s := pressed; s != nil; s = rt.states[s.parent] {
		if s.flags&flagScrollX == 0 {
			continue
		}
		x, _ := s.local(rt.pointerX, rt.pointerY)
		edge := min(float32(dragScrollEdge), s.w/2)
		dx := min(x-edge, 0) + max(x-(s.w-edge), 0)
		if dx != 0 && scrollBy(s, max(-edge, min(dx, edge))/2, 0) {
			rt.animating = true
		}
		return
	}
}

// scrollTextSelection follows a drag""",
    ), (
        "func (rt *engine) scrollTextSelection() {\n",
        "func (rt *engine) scrollTextSelection() {\n\trt.scrollTextSelectionHorizontally()\n",
    )]
    # AX setters cache their argument in AppKit even when the next projected
    # password value is still empty. Redact that cache, retaining the original
    # argument only for the editor action.
    edits["internal/darwin/access.go"] = [
        (
            'method("setAccessibilityValue:", func(self id, cmd objc.SEL, value id) {\n'
            '\t\t\tsendSuper(self, "MyGoAccessibilityElement", cmd, uintptr(value))',
            'method("setAccessibilityValue:", func(self id, cmd objc.SEL, value id) {\n'
            '\t\t\tcached := value\n'
            '\t\t\tif el := b().accessElementOf(self); el != nil && el.node.States&platform.AccessPassword != 0 {\n'
            '\t\t\t\tcached = nsString("")\n'
            '\t\t\t}\n'
            '\t\t\tsendSuper(self, "MyGoAccessibilityElement", cmd, uintptr(cached))',
        ),
        (
            'method("setAccessibilitySelectedText:", func(self id, cmd objc.SEL, text id) {\n'
            '\t\t\tsendSuper(self, "MyGoAccessibilityElement", cmd, uintptr(text))',
            'method("setAccessibilitySelectedText:", func(self id, cmd objc.SEL, text id) {\n'
            '\t\t\tcached := text\n'
            '\t\t\tif el := b().accessElementOf(self); el != nil && el.node.States&platform.AccessPassword != 0 {\n'
            '\t\t\t\tcached = nsString("")\n'
            '\t\t\t}\n'
            '\t\t\tsendSuper(self, "MyGoAccessibilityElement", cmd, uintptr(cached))',
        ),
    ]
    # An accessibility request can read the last frame after the app resets a
    # ListState. The frame's reference survives, but its list state is gone.
    edits["ui/access.go"] = [
        (
            "if f := focused.rowsOfElement(); f != nil && f.s.cursor() != nil {",
            "if f := focused.rowsOfElement(); f != nil && f.s != nil && f.s.cursor() != nil {",
        ),
        (
            "if f := e.parent.listOf(); e.listRow && f != nil {",
            "if f := e.parent.listOf(); e.listRow && f != nil && f.s != nil {",
        ),
        (
            "if f := e.rowsOf; f != nil {",
            "if f := e.rowsOf; f != nil && f.s != nil {",
        ),
    ]
    edits["ui/list.go"] = [
        (
            "set, end, near, offset, hint bool",
            "set, end, near, offset, hint bool\n\tanchor bool",
        ),
        (
            "// ScrollIntoView scrolls the list as little as shows row whole, as",
            """// AnchorRow keeps row's top inset DIPs above the viewport's top in the
// next layout. Unlike navigation it preserves an in-flight wheel gesture.
func (s *ListState) AnchorRow(row int, inset float32) {
	s.req = listRequest{set: true, anchor: true, row: row, y: float64(inset)}
}

// ScrollIntoView scrolls the list as little as shows row whole, as""",
        ),
        (
            "\tcase st.scrollY != s.wroteY && !s.req.set && s.following",
            "\tcase st.scrollY != s.wroteY && s.req.anchor:\n"
            "\t\t// Include wheel input delivered after the anchor was captured.\n"
            "\t\ts.req.y += st.scrollY - s.wroteY\n"
            "\t\ts.following = false\n"
            "\tcase st.scrollY != s.wroteY && !s.req.set && s.following",
        ),
        (
            "\t\tcase req.near:\n",
            "\t\tcase req.anchor:\n\t\t\tya = -req.y\n\t\tcase req.near:\n",
        ),
        (
            "\t\t\ts.req = listRequest{set: true, offset: true, y: max(0, st.scrollY)}\n"
            "\t\t}\n\t\tst.list = s",
            "\t\t\ts.req = listRequest{set: true, offset: true, y: max(0, st.scrollY)}\n"
            "\t\t} else if s.laidOut && !st.movedIn(rt.frame) {\n"
            "\t\t\t// Seed the remounted node so TrackScroll can distinguish an\n"
            "\t\t\t// explicit offset from the position the list last published.\n"
            "\t\t\tst.scrollY = s.wroteY\n"
            "\t\t}\n\t\tst.list = s",
        ),
        ("s.following = s.FollowEnd && atEnd", "s.following = atEnd"),
        ("s.following = s.FollowEnd && top > 0", "s.following = top > 0"),
        ("case r.end || s.following:", "case r.end || s.FollowEnd && s.following:"),
        ("case req.end || s.following && !req.set:", "case req.end || s.FollowEnd && s.following && !req.set:"),
        ("!s.req.set && s.following && s.followLag.value", "!s.req.set && s.FollowEnd && s.following && s.followLag.value"),
        ("if s.FollowAnimation == nil || !s.following", "if s.FollowAnimation == nil || !s.FollowEnd || !s.following"),
    ]
    # Keep bullets compact while ordered lists retain room for tabular digits.
    edits["ui/markdown/view.go"] = [(
        "width := th.em(th.ListIndent)\n\tif b.Ordered {",
        "width := th.em(th.ListIndent)\n\tif !b.Ordered {\n"
        "\t\twidth = min(width, th.em(1.4))\n\t}\n\tif b.Ordered {",
    )]
    edits["ui/markdown/view.go"].append((
        'ui.Text(c, bullets[min(depth, 2)]).TextColor(th.Muted).Width(width - th.em(0.5)).TextAlign(ui.Center)',
        '''ui.Text(c, bullets[min(depth, 2)]).TextColor(th.Muted.Alpha(0)).Width(width - th.em(0.5)).TextAlign(ui.Center).Draw(func(p *ui.Painter, r ui.Rect) {
                size := th.em(0.28)
                marker := ui.Rect{X: r.X + (r.W-size)/2, Y: r.Y + (r.H-size)/2 + th.em(0.08), W: size, H: size}
                switch depth {
                case 0:
                    p.Fill(marker, th.Muted, size/2)
                case 1:
                    p.Stroke(marker, th.Muted, size/2, th.em(0.055))
                default:
                    p.Fill(marker, th.Muted, 0)
                }
            })''',
    ))
    edits["ui/markdown/view.go"].append((
        "case st.o.OnLink != nil:",
        'case st.o.OnLink != nil && !strings.HasPrefix(dest, "#"):',
    ))
    edits["ui/markdown/view.go"].extend([
        ("\tReveal *Reveal\n", "\tReveal *Reveal\n\tOnRevealed func()\n"),
        (
            "\tif revealing || st.reveal.fading() {\n",
            "\tif !streaming && !revealing && !st.reveal.fading() && o.OnRevealed != nil {\n"
            "\t\to.OnRevealed()\n\t}\n"
            "\tif revealing || st.reveal.fading() {\n",
        ),
    ])
    # Search marks split inline code into differently colored spans. Keep the
    # rounded padding at the outer ends, and join adjacent backgrounds at the
    # glyph boundary so their translucent fills never overlap.
    edits["ui/richtext.go"] = [(
        "sp.runs(line, func(k, i, _ int, x0, x1 float32) {",
        "sp.runs(line, func(k, i, j int, x0, x1 float32) {",
    ), (
        "\t\t\tp.Fill(Rect{x + x0 - px, y + line.Baseline - size*0.98, x1 - x0 + 2*px, size * 1.32}, sp.spans[k].Background, r)",
        """            joins := func(g int) bool {
                if g < 0 || g >= len(line.Glyphs) {
                    return false
                }
                n := sp.at(line.Glyphs[g].Cluster)
                return n >= 0 && sp.spans[n].Background.A > 0 &&
                    sp.spans[n].Radius > 0 && line.Glyphs[g].Size == size
            }
            left, right := x0-px, x1+px
            clipLeft, clipRight := left, right
            if joins(i-1) {
                left, clipLeft = x0-max(px, r), x0
            }
            if joins(j) {
                right, clipRight = x1+max(px, r), x1
            }
            rect := Rect{x + left, y + line.Baseline - size*0.98, right-left, size * 1.32}
            p.Clip(Rect{x + clipLeft, rect.Y, clipRight-clipLeft, rect.H}, 0, func() {
                p.Fill(rect, sp.spans[k].Background, r)
            })""",
    )]
    edits["ui/split.go"] = [(
        "line := t.Border\n\t\t\t\tif held || handle.Hovered() {\n\t\t\t\t\tline = t.Accent\n\t\t\t\t}\n\t\t\t\tp.Fill(r, line, 0)",
        "p.Fill(r, t.Border, 0)",
    )]
    # Go forbids overlays inside GOMODCACHE, so patch an isolated project cache.
    revision = hashlib.sha256(pathlib.Path(__file__).read_bytes()).hexdigest()[:16]
    cache = root / ".cache" / "mygo-input-style"
    cache.mkdir(parents=True, exist_ok=True)
    patched_module = cache / revision
    if not patched_module.exists():
        with tempfile.TemporaryDirectory(prefix="prepare-", dir=cache) as tmp:
            prepared = pathlib.Path(tmp) / "mygo"
            shutil.copytree(source, prepared)
            prepared.chmod(0o755)
            for name, changes in edits.items():
                original = source / name
                content = original.read_text()
                for before, after in changes:
                    if content.count(before) != 1:
                        raise SystemExit(f"MyGo input paint changed: review {name}: {before}")
                    content = content.replace(before, after, 1)
                patched = prepared / name
                patched.chmod(0o644)
                patched.write_text(content)
            try:
                prepared.rename(patched_module)
            except OSError:
                if not patched_module.is_dir():
                    raise
    # A temporary modfile leaves the checked-in module and sums unchanged.
    with tempfile.TemporaryDirectory(prefix="sasa-mygo-") as tmp:
        modfile = pathlib.Path(tmp) / "go.mod"
        modfile.write_text(
            (root / "go.mod").read_text()
            + "\nreplace github.com/egoist/mygo => " + json.dumps(str(patched_module)) + "\n"
        )
        shutil.copyfile(root / "go.sum", pathlib.Path(tmp) / "go.sum")
        return subprocess.call([toolchain, command, f"-modfile={modfile}", *args])


if __name__ == "__main__":
    sys.exit(main())
