package ui

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/peer"
	"github.com/shenming0821/Sasa/internal/storage"
)

func (s *session) hasDraftPeer(id string) bool {
	return slices.ContainsFunc(s.saved.DraftPeers, func(p storage.DraftPeer) bool { return p.ID == id })
}

func (a *App) addDraftPeer(target *session) {
	if target == nil || a.hasDraftPeer(target.saved.PeerID) {
		return
	}
	a.saved.DraftPeers = append(a.saved.DraftPeers, storage.DraftPeer{
		ID: target.saved.PeerID, Alias: target.saved.Alias, Agent: target.kind,
	})
	a.scheduleSave()
}

// Freeze the selected turns and patches when attached. File references retain
// only the workspace path, so the receiving runtime controls file access.
func (a *App) appendContext(s *session, label string, selection *peer.ContextSelection) {
	body, images, err := s.shareContext("", selection)
	if err != nil {
		s.State.Error = err.Error()
		return
	}
	if len(images) > 0 {
		a.forSession(s).addImages(images)
	} else {
		if strings.TrimSpace(body) == "" {
			s.State.Error = "没有可引用的内容"
			return
		}
		ref := storage.DraftReference{Label: strings.Join(strings.Fields(label), " "), Body: body}
		if len(selection.Files) > 0 {
			ref.File = selection.Files[0]
		}
		if !slices.Contains(s.saved.DraftReferences, ref) {
			s.saved.DraftReferences = append(s.saved.DraftReferences, ref)
			if _, err := s.draftPrompt(s.State.Draft); err != nil {
				s.saved.DraftReferences = s.saved.DraftReferences[:len(s.saved.DraftReferences)-1]
				s.State.Error = err.Error()
				return
			}
		}
		a.scheduleSave()
	}
	a.jumpPeer(s)
}

func (s *session) draftPrompt(draft string) (string, error) {
	text := codeCommentPrompt(s.saved.DraftComments, draft)
	if len(s.saved.DraftReferences) == 0 {
		return text, nil
	}
	var out strings.Builder
	out.WriteString(text)
	for _, ref := range s.saved.DraftReferences {
		if out.Len()+len(ref.Body) > 64<<10 {
			return "", fmt.Errorf("任务和引用合计超过 64 KiB")
		}
		out.WriteString(ref.Body)
	}
	return strings.TrimLeft(out.String(), "\n"), nil
}

func (a *App) peerDraftStrip(c *native.Context) {
	if len(a.saved.DraftPeers)+len(a.saved.DraftReferences) == 0 {
		return
	}
	t := c.Theme()
	native.Scroll(c.Key("peer-draft")).FillWidth().MaxHeight(92).Children(func() {
		native.Row(c).FillWidth().Wrap().Gap(5).Children(func() {
			for i, recipient := range a.saved.DraftPeers {
				row := c.Key(recipient.ID)
				color, alias := t.Accent, recipient.Alias
				if target := a.findPeer(recipient.ID); target != nil && target.open {
					alias = target.saved.Alias
				} else {
					color = t.Danger
				}
				removed := false
				native.Row(row).Height(26).Padding(0, 3, 0, 8).Gap(5).AlignItems(native.Center).
					Radius(8).Background(color.Alpha(.10)).Children(func() {
					agentIcon(row, recipient.Agent, 14)
					native.Text(row, "@"+alias).FontSize(12).FontWeight(500).TextColor(color).SingleLine().MaxWidth(155).Tooltip(alias)
					removed = removeDraftButton(row, "移除协作对象 "+alias)
				})
				if removed {
					a.saved.DraftPeers = slices.Delete(a.saved.DraftPeers, i, i+1)
					a.scheduleSave()
					break
				}
			}
			for i, ref := range a.saved.DraftReferences {
				row := c.Key(fmt.Sprintf("reference-%d", i))
				removed := false
				native.Row(row).Height(26).Gap(1).Padding(0, 3, 0, 1).AlignItems(native.Center).
					Radius(8).Background(t.SurfaceHover).Children(func() {
					b := quietButton(row, "预览"+ref.Label).Padding(4, 5).KeepFocus().Gap(5).AlignItems(native.Center)
					b.Children(func() {
						if ref.File != "" {
							drawFileIcon(row, ref.File, 13, false)
						} else {
							native.Icon(row, fileIcon).Size(13, 13)
						}
						native.Text(row, ref.Label).FontSize(12).TextColor(t.Text).SingleLine().MaxWidth(180)
					})
					if b.Clicked() {
						if a.peer.previewReference == i+1 {
							a.peer.previewReference = 0
						} else {
							a.peer.previewReference = i + 1
						}
					}
					removed = removeDraftButton(row, "移除"+ref.Label)
				})
				if removed {
					a.saved.DraftReferences = slices.Delete(a.saved.DraftReferences, i, i+1)
					a.peer.previewReference = 0
					a.scheduleSave()
					break
				}
			}
		})
	})
	if index := a.peer.previewReference - 1; index >= 0 && index < len(a.saved.DraftReferences) {
		ref := a.saved.DraftReferences[index]
		native.Scroll(c.Key("preview-" + ref.Label)).MaxHeight(130).FillWidth().Radius(8).Background(t.Surface).Children(func() {
			native.Column(c).FillWidth().Padding(8).Gap(4).Children(func() {
				if ref.File != "" && quietButtonText(c, "打开 "+ref.File) {
					root := a.workspaceRoot(a.State.Cwd)
					a.openFileWithPreview(root, filepath.Join(root, ref.File), true)
				}
				if preview := a.referencePreview(ref); preview != "" {
					native.Text(c, preview).Selectable().FillWidth().FontSize(12)
				}
			})
		})
	}
}

func removeDraftButton(c *native.Context, label string) bool {
	return quietIconButton(c, label).Size(19, 19).KeepFocus().Children(func() {
		native.Icon(c, tabCloseIcon).Size(12, 12)
	}).Clicked()
}

func (a *App) referencePreview(ref storage.DraftReference) string {
	if ref.File == "" {
		return strings.TrimSpace(ref.Body)
	}
	root := a.workspaceRoot(a.State.Cwd)
	for _, d := range a.files {
		if d.root == root && d.path == filepath.Join(root, ref.File) && d.gitReview == nil && d.buffer != nil {
			snap := d.buffer.Snapshot()
			const limit = 4096
			text := snap.Slice(0, min(snap.Len(), limit))
			if snap.Len() > limit {
				text += "\n…"
			}
			return text
		}
	}
	return ""
}
