package ui

import (
	"context"
	"errors"
	"strings"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/editor"
)

func (d *filePage) languageLabel() string {
	if d.language == "plain" {
		return "纯文本"
	}
	if d.language != "" {
		return d.language
	}
	if lexer := editorLexerFor(d.path, ""); lexer != nil {
		return lexer.Config().Name
	}
	return "自动"
}

func (d *filePage) openLanguagePicker() {
	d.languagePicker = true
	d.languageQuery = ""
	d.languageList.ScrollTo(0, native.Start)
}

func (a *App) setEditorLanguage(d *filePage, language string) {
	language = normalizeEditorLanguage(language)
	d.languagePicker = false
	d.languageQuery = ""
	if d.language == language {
		return
	}
	d.language = language
	a.resetEditorHighlight(d)
}

func (a *App) resetEditorHighlight(d *filePage) {
	d.cancelEditorHighlight()
	d.highlightBaseline = editorHighlightBaseline{}
	d.highlightBuffer = nil
	d.highlightVersion = 0
	d.highlightLanguage = ""
	d.highlightPaintSnapshot = native.TextSnapshot{}
	d.highlightWindow = editorHighlightWindow{}
	d.highlights = nil
	d.gitLeftHighlights = nil
	d.gitRightHighlights = nil
	d.gitSyntaxSources = nil
	d.highlightRepair = true
	a.requestHighlight(d)
}

func (a *App) editorLanguageStatus(c *native.Context, d *filePage, t *native.Theme) {
	label := d.languageLabel()
	trigger := quietButton(c, "语言模式 "+label).Padding(3, 6)
	a.focusPressedPane(trigger)
	trigger.Children(func() {
		native.Text(c, label).FontSize(10).TextColor(t.TextMuted).SingleLine()
		labelChevron(c, 10)
	})
	if trigger.Clicked() {
		if d.languagePicker {
			d.languagePicker = false
		} else {
			d.openLanguagePicker()
		}
	}
	native.PopoverBase(c, trigger, &d.languagePicker, func(panel native.Element) {
		panel.AttachTo(trigger, native.AnchorTopStart, native.AnchorBottomStart).Width(280).Padding(8).Radius(8).
			Background(t.Background).Border(1, t.Border).Shadow(0, 6, 20, 0, native.RGBA(0, 0, 0, .18))
		native.Column(c).FillWidth().Gap(6).Children(func() {
			native.Text(c, "语言模式").FontSize(11).TextColor(t.TextMuted)
			input := native.TextInputBase(c, &d.languageQuery).Label("搜索语言模式").Placeholder("搜索语言").FillWidth().FontSize(12).AutoFocus()
			if input.Changed() {
				d.languageList.ScrollTo(0, native.Start)
			}
			choices := editorLanguageChoices(d.languageQuery)
			d.languageList.Key = func(index int) any { return choices[index].Value }
			if len(choices) == 0 {
				native.Text(c, "没有匹配的语言模式").FontSize(12).TextColor(t.TextMuted).Padding(8)
				return
			}
			native.List(c.Key("editor-languages"), &d.languageList, len(choices), func(index int) {
				choice := choices[index]
				key := choice.Value
				if key == "" {
					key = "auto"
				}
				row := quietButton(c.Key("editor-language-"+key), "语言模式 "+choice.Label).FillWidth().Padding(5, 8).Justify(native.Start)
				row.Children(func() {
					native.Row(c).FillWidth().AlignItems(native.Center).Gap(6).Children(func() {
						native.Text(c, choice.Label).FontSize(12).SingleLine().Grow(1).MinWidth(0)
						if d.language == choice.Value {
							native.Text(c, "✓").FontSize(12)
						}
					})
				})
				if row.Clicked() {
					a.setEditorLanguage(d, choice.Value)
				}
			}).FillWidth().Height(260)
		})
	})
}

func (a *App) editorLineEndingStatus(c *native.Context, d *filePage, t *native.Theme) {
	eligible := d.kind == "file" && !d.dirty() && !d.saving &&
		(d.file.Reason == "" || d.file.Reason == editor.MixedLineEndingsReadOnly) &&
		(d.file.Mixed || strings.Contains(d.file.Text, "\n"))
	if !eligible {
		d.endingPicker = false
	}
	if d.convertingEndings {
		return
	}
	if eligible {
		label := "LF"
		if d.file.Mixed {
			label = "混合"
		} else if d.file.CRLF {
			label = "CRLF"
		}
		trigger := quietButton(c, "换行符 "+label).Padding(3, 6)
		a.focusPressedPane(trigger)
		trigger.Children(func() {
			native.Text(c, label).FontSize(10).TextColor(t.TextMuted).SingleLine()
			labelChevron(c, 10)
		})
		if trigger.Clicked() {
			d.endingPicker = !d.endingPicker
		}
		native.PopoverBase(c, trigger, &d.endingPicker, func(panel native.Element) {
			panel.AttachTo(trigger, native.AnchorTopStart, native.AnchorBottomStart).Width(150).Padding(4).Radius(8).
				Background(t.Background).Border(1, t.Border).Shadow(0, 6, 20, 0, native.RGBA(0, 0, 0, .18))
			native.Column(c).FillWidth().Children(func() {
				for _, choice := range []struct {
					label string
					crlf  bool
				}{{"转换为 LF", false}, {"转换为 CRLF", true}} {
					current := !d.file.Mixed && d.file.CRLF == choice.crlf
					row := quietButton(c, choice.label).FillWidth().Padding(6, 8).Justify(native.Start).Disabled(current)
					row.Children(func() {
						native.Row(c).FillWidth().AlignItems(native.Center).Gap(6).Children(func() {
							native.Text(c, choice.label).FontSize(12).Grow(1)
							if current {
								native.Text(c, "✓").FontSize(12)
							}
						})
					})
					if row.Clicked() {
						a.convertEditorLineEndings(d, choice.crlf)
					}
				}
			})
		})
		return
	}
	ending := "LF"
	if d.file.Mixed {
		ending = "混合"
	} else if d.file.CRLF {
		ending = "CRLF"
	}
	native.Text(c, ending).FontSize(10).TextColor(t.TextMuted)
}

func (a *App) convertEditorLineEndings(d *filePage, crlf bool) {
	if d.dirty() {
		d.err = "请先保存未保存编辑，再转换换行符"
		return
	}
	if d.kind != "file" || !(d.file.Reason == "" || d.file.Reason == editor.MixedLineEndingsReadOnly) || d.saving || d.convertingEndings || !a.canAsync() {
		return
	}
	if !d.file.Mixed && d.file.CRLF == crlf {
		return
	}
	d.endingPicker = false
	d.convertingEndings = true
	d.saving = true
	d.err = ""
	base := d.file
	a.cancelFileRead(d)
	d.diskEpoch++
	epoch, id, path := d.diskEpoch, d.id, d.path
	convert := a.convertLineEndingsFile
	if convert == nil {
		convert = editor.ConvertLineEndings
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		result, err := convert(ctx, base, crlf)
		a.update(func() {
			if a.files[id] != d || d.id != id || d.path != path || d.diskEpoch != epoch {
				d.convertingEndings = false
				d.saving = false
				a.finishFileSave(d, false)
				return
			}
			d.convertingEndings = false
			d.saving = false
			if err != nil {
				d.err = err.Error()
				d.conflict = errors.Is(err, editor.ErrConflict)
				a.finishFileSave(d, false)
				return
			}
			d.file = result
			d.savedText = base.Text
			d.modified = d.buffer == nil || d.buffer.String() != base.Text
			d.err = ""
			d.conflict = false
			a.refreshGit(a.workspace(d.root))
			if base.Reason != "" {
				a.resetEditorHighlight(d)
			}
			if d.saveAgain && d.dirty() {
				a.saveFile(d, d.saveForce, d.saveRecreate, nil)
			} else {
				a.finishFileSave(d, true)
			}
		})
	}()
}
