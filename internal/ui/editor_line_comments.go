package ui

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/storage"
)

type editorLineComment struct {
	anchor, line    int
	dragging, focus bool
	record          storage.CodeComment
}

func (d *filePage) beginLineComment(snap native.TextSnapshot, anchor, line int) {
	first, last := min(anchor, line), max(anchor, line)
	start, _ := snap.LineRange(first)
	_, end := snap.LineRange(last)
	path, err := filepath.Rel(d.root, d.path)
	if err != nil {
		path = d.path
	}
	d.comment = &editorLineComment{anchor: anchor, line: line, focus: true, record: storage.CodeComment{
		Path: path, First: first + 1, Last: last + 1, Code: snap.Slice(start, end),
	}}
}

func (d *filePage) handleCommentPointer(ev native.InputEvent, snap native.TextSnapshot) bool {
	if ev.Kind != native.InputPointerDown && (d.comment == nil || !d.comment.dragging) {
		return false
	}
	y := ev.Y + d.scroll.Y - 8
	line := min(snap.LineCount()-1, max(0, d.lines.At(y)))
	switch ev.Kind {
	case native.InputPointerDown:
		if ev.Button != 0 || d.comment != nil || ev.X < 0 || ev.X >= editorTextX || y < 0 || y >= d.lines.Top(snap.LineCount()) {
			return false
		}
		d.comment = &editorLineComment{anchor: line, line: line, dragging: true}
	case native.InputPointerMove, native.InputPointerUp:
		d.comment.line = line
		if ev.Kind == native.InputPointerUp {
			d.beginLineComment(snap, d.comment.anchor, line)
		}
	default:
		return false
	}
	return true
}

func codeCommentLabel(comment storage.CodeComment) string {
	label := fmt.Sprintf("%s L%d", filepath.Base(comment.Path), comment.First)
	if comment.Last != comment.First {
		label += fmt.Sprintf("–L%d", comment.Last)
	}
	return label
}

func codeCommentPrompt(comments []storage.CodeComment, draft string) string {
	var out strings.Builder
	for _, comment := range comments {
		fmt.Fprintf(&out, "%s（第 %d–%d 行）\n%s\n\n", comment.Path, comment.First, comment.Last, comment.Question)
		// Indented Markdown keeps even embedded fences inside the code sample.
		out.WriteString("    ")
		out.WriteString(strings.ReplaceAll(comment.Code, "\n", "\n    "))
		out.WriteString("\n\n")
	}
	out.WriteString(strings.TrimSpace(draft))
	return strings.TrimRight(out.String(), "\n")
}

func (a *App) addEditorComment(d *filePage) {
	comment := d.comment.record
	comment.Question = strings.TrimSpace(comment.Question)
	if comment.Question == "" {
		return
	}
	root := a.application()
	var target *session
	for _, s := range root.sessions {
		if !s.open || root.workspaceRoot(s.State.Cwd) != d.root {
			continue
		}
		if sessionTabID(s.id) == d.openedFrom {
			target = s
			break
		}
		if target == nil || s == root.session {
			target = s
		}
	}
	if target == nil {
		root.newSession(d.root)
		target = root.session
	} else {
		root.selectSession(target)
	}
	target.saved.DraftComments = append(target.saved.DraftComments, comment)
	target.composerFocus = true
	d.comment = nil
}

func (a *App) editorCommentForm(c *native.Context, d *filePage, width float32) {
	note := d.comment
	if note == nil || note.dragging {
		return
	}
	t := c.Theme()
	top := 8 + d.lines.Top(max(note.anchor, note.line)+1) - d.scroll.Y
	top = max(0, min(top, d.scroll.Bounds(c).H-110))
	native.Column(c.Key("line-comment")).Attach(native.AnchorTopLeft, native.AnchorTopLeft).
		Left(d.hscroll.X+8).Top(top).Width(max(1, min(400, width-20))).Padding(8).Gap(4).
		Radius(7).Background(t.Surface).Border(1, t.Border).Children(func() {
		input := native.TextAreaBase(c, &note.record.Question).Label("代码提问").Placeholder("对选中代码提问…").FillWidth().Lines(2, 2)
		if note.focus {
			input.Focus()
			note.focus = false
		}
		composing := input.Composing()
		input.OnTextKey(a.paneTextKey(func(k native.TextKey) bool {
			if composing || d.comment != note {
				return false
			}
			switch {
			case k.Key == native.KeyEscape:
				d.comment = nil
				d.focus = true
			case k.Key == native.KeyEnter && (k.Mods == native.Cmd || k.Mods == native.Ctrl):
				note.record.Question = k.Text()
				a.addEditorComment(d)
			default:
				return false
			}
			return true
		}))
		native.Row(c).FillWidth().Gap(6).AlignItems(native.Center).Children(func() {
			native.Text(c, codeCommentLabel(note.record)).SingleLine().FontSize(11).Grow(1).MinWidth(0)
			if actionButton(c, "取消").Clicked() {
				d.comment = nil
				d.focus = true
			}
			if actionButton(c, "加入提问").Disabled(strings.TrimSpace(note.record.Question) == "").Clicked() {
				a.addEditorComment(d)
			}
		})
	})
}

func (a *App) draftCodeComments(c *native.Context) {
	for index, comment := range a.saved.DraftComments {
		row := c.Key(fmt.Sprintf("code-comment-%d", index))
		removed := false
		native.Row(row).FillWidth().Gap(4).AlignItems(native.Center).Children(func() {
			if actionButton(row, codeCommentLabel(comment)).Tooltip(comment.Question).Clicked() {
				if a.expandedCodeComment == index+1 {
					a.expandedCodeComment = 0
				} else {
					a.expandedCodeComment = index + 1
				}
			}
			if quietIconButton(row, "移除代码引用").Size(22, 22).Children(func() {
				native.Text(row, "×")
			}).Clicked() {
				removed = true
			}
		})
		if removed {
			a.saved.DraftComments = slices.Delete(a.saved.DraftComments, index, index+1)
			a.expandedCodeComment = 0
			return
		}
		if a.expandedCodeComment == index+1 {
			native.Scroll(row).FillWidth().MaxHeight(140).Children(func() {
				native.Text(row, comment.Path+"\n"+comment.Question+"\n\n"+comment.Code).FontSize(12)
			})
		}
	}
}
