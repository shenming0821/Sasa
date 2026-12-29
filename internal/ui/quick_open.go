package ui

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/workspace"
)

const quickOpenRecentLimit = 10
const quickOpenRowHeight = 30
const quickOpenPageSize = 60
const quickOpenBackgroundThreshold = 2048

// quickOpenState drives the Cmd+P file picker. The modal shares the
// @-completion indexing pattern: workspace.Index runs in the background and
// keystrokes filter the cached result, with the file page's pendingLocation
// carrying a ":line" jump into the editor.
type quickOpenState struct {
	open           bool
	query          string
	lineTarget     *filePage
	root           string
	selected       int
	reveal         bool
	files          []quickOpenFile
	filesRoot      string
	filesChecked   time.Time
	filesRevision  uint64
	filesLoading   bool
	filesError     string
	filesTruncated bool
	filesVersion   uint64
	filtered       quickOpenResults
	filterKey      string
	filterCancel   context.CancelFunc
	filterRequest  uint64
	filterSubmit   *quickOpenQuery
	resultLimit    int
	list           native.ListState
	window         quickOpenWindow
	windowWidth    int
	windowHeight   int
	returnTerminal string
	newWindow      func(mygo.FlyoutOptions, func()) quickOpenWindow
}

type quickOpenWindow interface {
	Destroy()
	Invalidate()
	SetSize(int, int)
}

type quickOpenItem struct {
	rel, name, parent, path string
}

type quickOpenFile struct {
	quickOpenItem
	lowerPath, lowerName string
	depth                int
}

type quickOpenResults struct {
	recent  []quickOpenItem
	files   []quickOpenFile
	matches []int
}

func (r quickOpenResults) len() int {
	return len(r.recent) + len(r.matches)
}

func (r quickOpenResults) item(i int) quickOpenItem {
	if i < len(r.recent) {
		return r.recent[i]
	}
	return r.files[r.matches[i-len(r.recent)]].quickOpenItem
}

type quickOpenQuery struct {
	name         string
	line, column int
	symbol       string
}

func (a *App) openQuickOpen() {
	a.openQuickPicker(nil)
}

func (a *App) openGoToLine() {
	if d := a.currentFile(); d != nil && d.kind == "file" && d.loaded && d.buffer != nil {
		a.openQuickPicker(d)
	}
}

func (a *App) openQuickPicker(target *filePage) {
	if a.quitting || a.quitDialog || a.settingsOpen || a.sessionRenameOpen ||
		a.worktreeRenameOpen || a.worktreeCreate != nil || a.fileAction.open || a.viewerOpen {
		return
	}
	root := a.application()
	q := &root.quickOpen
	if !q.open {
		q.returnTerminal = ""
		if page := root.currentTerminal(); page != nil {
			q.returnTerminal = page.id
		}
	}
	q.root = a.workspaceCwd()
	q.open = true
	q.lineTarget = target
	q.query = ""
	q.selected = 0
	q.cancelFilter()
	if target != nil {
		q.query = ":"
		return
	}
	if q.filesRoot != q.root {
		q.files = nil
	}
	root.loadQuickOpenFiles(false)
}

// loadQuickOpenFiles indexes the picked workspace once, then serves the picker
// from memory. Results stay usable while a refresh is in flight.
func (a *App) loadQuickOpenFiles(force bool) {
	root := a.application()
	q := &root.quickOpen
	dir := q.root
	if dir == "" || q.filesLoading || !a.canAsync() {
		return
	}
	w := root.workspace(dir)
	if !force && q.filesRevision == w.filesRevision {
		fresh := q.filesRoot == dir && q.filesError == "" && time.Since(q.filesChecked) < completionFilesTTL
		retryWait := q.filesError != "" && time.Since(q.filesChecked) < completionRetryDelay
		if fresh || retryWait {
			return
		}
	}
	q.filesLoading = true
	root.startWatcher(w)
	watcher, revision := w.watcher, w.filesRevision
	ctx, cancel := a.projectContext(30 * time.Second)
	a.runBackgroundFileTaskContext(ctx, func() {
		defer cancel()
		result, err := indexWorkspaceFiles(ctx, dir, watcher)
		var files []quickOpenFile
		if err == nil {
			files = indexQuickOpenFiles(dir, result.Entries)
		}
		a.update(func() {
			qq := &root.quickOpen
			qq.filesLoading = false
			if qq.window != nil {
				qq.window.Invalidate()
			}
			if qq.root != dir || revision != w.filesRevision {
				return
			}
			qq.filesRevision = revision
			qq.filesChecked = time.Now()
			if err != nil {
				qq.filesError = err.Error()
				return
			}
			qq.filesError = ""
			qq.filesRoot = dir
			qq.filesVersion++
			qq.filesTruncated = result.Truncated
			qq.files = files
		})
	})
}

// parseQuickQuery splits a quick-open query into its file-name filter and a
// trailing location, as in "foo.go:12:3". A ":line" or ":line:column" tail
// (and a bare trailing colon while one is being typed) comes off the filter;
// anything else stays part of the name. An "@symbol" tail parses out too; the
// picker's symbol mode is not implemented yet, so the name before it is what
// still filters files.
func parseQuickQuery(text string) quickOpenQuery {
	q := quickOpenQuery{name: text}
	if i := strings.LastIndexByte(q.name, ':'); i >= 0 {
		before, tail := q.name[:i], q.name[i+1:]
		switch n, ok := quickOpenNumber(tail); {
		case tail == "":
			q.name = before
		case ok:
			q.name = before
			if j := strings.LastIndexByte(before, ':'); j >= 0 {
				if m, ok := quickOpenNumber(before[j+1:]); ok {
					q.name, q.line, q.column = before[:j], m, n
					break
				}
			}
			q.line = n
		}
	}
	if i := strings.IndexByte(q.name, '@'); i >= 0 {
		q.name, q.symbol = q.name[:i], q.name[i+1:]
	}
	return q
}

func quickOpenNumber(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

func quickOpenLineLocation(text string) (fileLocation, bool) {
	text = strings.TrimPrefix(strings.TrimSpace(strings.ReplaceAll(text, "：", ":")), ":")
	lineText, columnText, hasColumn := strings.Cut(strings.TrimSpace(text), ":")
	line, valid := quickOpenNumber(strings.TrimSpace(lineText))
	if !valid || line < 1 {
		return fileLocation{}, false
	}
	column := 1
	if hasColumn && strings.TrimSpace(columnText) != "" {
		column, valid = quickOpenNumber(strings.TrimSpace(columnText))
	}
	return fileLocation{line: line, column: column}, valid && column > 0
}

func (a *App) acceptGoToLine(text string) {
	q := &a.quickOpen
	d := a.currentFile()
	location, valid := quickOpenLineLocation(text)
	if !valid || d == nil || d.kind != "file" || !d.loaded || d.buffer == nil || (q.lineTarget != nil && q.lineTarget != d) {
		return
	}
	d.pendingLocation = &location
	d.focus, d.focusOwner = true, nil
	q.open = false
}

// quickOpenRecent lists the root's open file pages, most recently visited
// first. Only tabs still open count; closed files leave no trace here.
func (a *App) quickOpenRecent() []*filePage {
	q := &a.quickOpen
	var recent []*filePage
	for _, d := range a.files {
		if d.kind == "file" && d.root == q.root {
			recent = append(recent, d)
		}
	}
	sort.Slice(recent, func(i, j int) bool { return recent[i].lastVisited.After(recent[j].lastVisited) })
	return recent[:min(len(recent), quickOpenRecentLimit)]
}

func quickOpenItemFor(root, abs, rel string) quickOpenItem {
	if rel == "" {
		if r, err := filepath.Rel(root, abs); err == nil {
			rel = filepath.ToSlash(r)
		}
	}
	parent := path.Dir(rel)
	if parent == "." || parent == "/" {
		parent = ""
	}
	return quickOpenItem{rel: rel, name: path.Base(rel), parent: parent, path: abs}
}

func indexQuickOpenFiles(root string, entries []workspace.Entry) []quickOpenFile {
	files := make([]quickOpenFile, 0, len(entries))
	for _, entry := range entries {
		if entry.Dir {
			continue
		}
		item := quickOpenItemFor(root, entry.Path, "")
		files = append(files, quickOpenFile{
			quickOpenItem: item,
			lowerPath:     strings.ToLower(item.rel),
			lowerName:     strings.ToLower(item.name),
			depth:         strings.Count(item.rel, "/"),
		})
	}
	slices.SortFunc(files, func(a, b quickOpenFile) int {
		if order := cmp.Compare(a.depth, b.depth); order != 0 {
			return order
		}
		if order := cmp.Compare(len(a.rel), len(b.rel)); order != 0 {
			return order
		}
		return strings.Compare(a.rel, b.rel)
	})
	return files
}

func filterQuickOpen(ctx context.Context, files []quickOpenFile, name string, recent []string) quickOpenResults {
	rank := make(map[string]int, len(recent))
	for i, path := range recent {
		rank[path] = i
	}
	var mru [quickOpenRecentLimit]int
	var base, parent []int
	for i, file := range files {
		if i%256 == 0 && ctx.Err() != nil {
			return quickOpenResults{}
		}
		if !strings.Contains(file.lowerPath, name) {
			continue
		}
		if position, ok := rank[file.path]; ok {
			mru[position] = i + 1
		} else if strings.Contains(file.lowerName, name) {
			base = append(base, i)
		} else {
			parent = append(parent, i)
		}
	}
	if len(recent) == 0 && len(parent) == 0 {
		return quickOpenResults{files: files, matches: base}
	}
	matches := make([]int, 0, len(recent)+len(base)+len(parent))
	for _, match := range mru {
		if match > 0 {
			matches = append(matches, match-1)
		}
	}
	matches = append(matches, base...)
	matches = append(matches, parent...)
	return quickOpenResults{files: files, matches: matches}
}

func (q *quickOpenState) cancelFilter() {
	if q.filterCancel != nil {
		q.filterCancel()
		q.filterCancel = nil
	}
	q.filterRequest++
	q.filterKey = ""
	q.filtered = quickOpenResults{}
	q.filterSubmit = nil
	q.resultLimit = quickOpenPageSize
}

func (a *App) quickOpenItems(query quickOpenQuery) quickOpenResults {
	q := &a.quickOpen
	recent := a.quickOpenRecent()
	if strings.TrimSpace(query.name) == "" {
		if q.filterKey != "" {
			q.cancelFilter()
		}
		items := make([]quickOpenItem, 0, len(recent))
		for _, d := range recent {
			items = append(items, quickOpenItemFor(q.root, d.path, ""))
		}
		return quickOpenResults{recent: items}
	}
	name := strings.ToLower(query.name)
	var b strings.Builder
	fmt.Fprintf(&b, "%d\x00%s\x00%s\x00%s\x00", q.filesVersion, q.root, q.filesRoot, name)
	paths := make([]string, 0, len(recent))
	for _, d := range recent {
		b.WriteString(d.path)
		b.WriteByte(0)
		paths = append(paths, d.path)
	}
	if q.filterKey == b.String() {
		return q.filtered
	}
	q.cancelFilter()
	q.filterKey = b.String()
	if q.filesRoot != q.root {
		return q.filtered
	}
	files := q.files
	if len(files) < quickOpenBackgroundThreshold || !a.canAsync() {
		q.filtered = filterQuickOpen(context.Background(), files, name, paths)
		return q.filtered
	}
	ctx, cancel := a.projectContext(30 * time.Second)
	q.filterCancel = cancel
	request, version := q.filterRequest, q.filesVersion
	go func() {
		defer cancel()
		result := filterQuickOpen(ctx, files, name, paths)
		select {
		case <-a.shutdown:
			return
		default:
		}
		a.updateView(func() {
			if q.filterRequest != request || q.filesVersion != version || !q.open {
				return
			}
			q.filterCancel = nil
			q.filtered = result
			if q.window != nil {
				q.window.Invalidate()
			}
		})
	}()
	return q.filtered
}

func (a *App) acceptQuickOpen(item quickOpenItem, query quickOpenQuery) {
	q := &a.quickOpen
	q.open = false
	q.cancelFilter()
	a.openFile(q.root, item.path)
	if query.line > 0 {
		if d := a.currentFile(); d != nil && d.root == q.root && d.path == item.path {
			d.pendingLocation = &fileLocation{line: query.line, column: max(query.column, 1)}
			d.pinFrame = 0
		}
	}
}

// The picker's panel pins to the top rather than Modal's center, so the
// input holds still while the result list grows and shrinks under it.
func (a *App) quickOpenView(c *native.Context) {
	if a.win == nil && a.quickOpen.newWindow == nil {
		a.quickOpenPanel(c)
		return
	}
	a.syncQuickOpenWindow(c)
}

// A separate transparent MyGo surface sits above native terminal views without
// hiding or resizing them. Only the parent frame creates and destroys it, so
// dismissing the dialog never releases a renderer while it is painting.
func (a *App) syncQuickOpenWindow(c *native.Context) {
	q := &a.quickOpen
	if !q.open {
		if q.filterKey != "" {
			q.cancelFilter()
		}
		if q.window != nil {
			q.window.Destroy()
		}
		return
	}
	width, height := c.Size()
	w, h := max(1, int(width)), max(1, int(height))
	if q.window == nil {
		q.list = native.ListState{}
		create := q.newWindow
		if create == nil {
			create = func(opts mygo.FlyoutOptions, closed func()) quickOpenWindow {
				window := mygo.NewFlyout(opts)
				window.OnClosed(closed)
				return window
			}
		}
		q.windowWidth, q.windowHeight = w, h
		q.window = create(mygo.FlyoutOptions{
			Parent: a.win, Placement: mygo.PlacementBottomStart,
			Width: w, Height: h, Focusable: true,
			Content: native.View(a.quickOpenWindowView),
		}, func() {
			q.window = nil
			q.open = false
			q.cancelFilter()
			q.lineTarget = nil
			if page := a.terminals[q.returnTerminal]; page != nil && a.activeTab == page.id {
				page.focus = true
			}
			q.returnTerminal = ""
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	} else if q.windowWidth != w || q.windowHeight != h {
		q.windowWidth, q.windowHeight = w, h
		q.window.SetSize(w, h)
	}
	q.window.Invalidate()
}

func (a *App) quickOpenWindowView(c *native.Context) {
	a.applyAppearance(c)
	c.Root().Background(native.Transparent)
	if c.Shortcut(native.Cmd, native.KeyP) {
		a.openQuickOpen()
	}
	if c.Shortcut(native.Ctrl, native.KeyG) {
		a.openGoToLine()
	}
	a.quickOpenPanel(c)
	if !a.quickOpen.open && a.win != nil {
		a.win.Invalidate()
	}
}

func (a *App) quickOpenPanel(c *native.Context) {
	q := &a.quickOpen
	native.DialogBase(c.Key("quick-open"), &q.open, func(backdrop, panel native.Element) {
		if c.Shortcut(native.Cmd, native.KeyW) {
			q.open = false
		}
		width, height := c.Size()
		t := c.Theme()
		top := min(140, max(48, height*0.12))
		backdrop.Background(native.RGBA(0, 0, 0, 0.4)).Justify(native.Start).AlignItems(native.Center)
		panel.Margin(top, 0, 0, 0).Padding(10).Gap(8).Radius(10).Background(t.Background).
			Border(1, t.Border.Alpha(.7)).Shadow(0, 10, 30, 0, native.RGBA(0, 0, 0, 0.3)).
			MaxHeight(height - top - 32)
		native.Column(c).Width(min(width-64, 560)).Gap(8).Children(func() {
			label, placeholder := "快速打开文件", "按文件名搜索（:行号 跳转）"
			if q.lineTarget != nil {
				label, placeholder = "跳转到行", "输入行号或行号:列号"
			}
			input := native.TextInput(c.Key("query"), &q.query).Label(label).Placeholder(placeholder).AutoFocus().FillWidth()
			composing := input.Composing()
			lineMode := func(text string) bool {
				return q.lineTarget != nil || strings.IndexAny(strings.TrimSpace(text), ":：") == 0
			}
			input.OnTextKey(func(k native.TextKey) bool {
				if composing {
					return false
				}
				switch k.Key {
				case native.KeyDown, native.KeyUp, native.KeyEnter, native.KeyTab:
				default:
					return false
				}
				if lineMode(k.Text()) {
					if k.Key == native.KeyEnter {
						a.acceptGoToLine(k.Text())
					}
					return true
				}
				// Keys can arrive before another frame. Read the editor's
				// current text instead of accepting the previous frame's result.
				query := parseQuickQuery(k.Text())
				items := a.quickOpenItems(query)
				count := items.len()
				q.selected = min(max(q.selected, 0), max(count-1, 0))
				switch k.Key {
				case native.KeyDown, native.KeyUp:
					if count > 0 {
						delta := 1
						if k.Key == native.KeyUp {
							delta = -1
						}
						q.selected = (q.selected + delta + count) % count
						q.resultLimit = max(q.resultLimit, q.selected+1)
						q.reveal = true
					}
					return true
				case native.KeyEnter, native.KeyTab:
					if count > 0 {
						a.acceptQuickOpen(items.item(q.selected), query)
					} else if q.filterCancel != nil {
						q.filterSubmit = &query
					}
					return true
				}
				return false
			})
			if lineMode(q.query) {
				if q.filterKey != "" {
					q.cancelFilter()
				}
				if input.Submitted() {
					a.acceptGoToLine(q.query)
				}
				hint := "打开文件后可跳转到指定行"
				if d := a.currentFile(); d != nil && d.kind == "file" && d.loaded && d.buffer != nil {
					hint = fmt.Sprintf("输入行号（1–%d）或行号:列号，按回车跳转", d.buffer.Snapshot().LineCount())
				}
				native.Text(c, hint).FontSize(12).TextColor(t.TextMuted)
				return
			}
			a.loadQuickOpenFiles(false)
			query := parseQuickQuery(q.query)
			items := a.quickOpenItems(query)
			count := items.len()
			q.selected = min(max(q.selected, 0), max(count-1, 0))
			submitted := input.Submitted()
			if submitted && q.filterCancel != nil {
				q.filterSubmit = &query
			}
			if q.filterCancel == nil && q.filterSubmit != nil {
				submitted = submitted || *q.filterSubmit == query
				q.filterSubmit = nil
			}
			if submitted && count > 0 {
				a.acceptQuickOpen(items.item(q.selected), query)
				return
			}
			a.quickOpenStatus(c, query, count)
			if count > 0 {
				if strings.TrimSpace(query.name) == "" {
					native.Text(c, "recently opened").FontSize(11).TextColor(t.TextMuted).Padding(0, 4)
				}
				q.resultLimit = max(q.resultLimit, quickOpenPageSize)
				displayed := min(count, q.resultLimit)
				q.list.Key = func(i int) any { return items.item(i).path }
				list := native.List(c, &q.list, displayed, func(i int) {
					a.quickOpenRow(c, items.item(i), i == q.selected, query)
				}).FillWidth()
				list.Height(min(height-top-140, float32(displayed)*quickOpenRowHeight+4))
				if _, last := q.list.Visible(); displayed < count && last >= displayed-5 {
					q.resultLimit += quickOpenPageSize
					c.Invalidate()
				}
				if q.reveal {
					q.list.ScrollIntoView(q.selected)
				}
			}
			if q.filesTruncated && strings.TrimSpace(query.name) != "" {
				native.Text(c, "结果不完整，请缩小搜索范围").FontSize(10).TextColor(t.TextMuted)
			}
		})
		q.reveal = false
	})
}

func (a *App) quickOpenStatus(c *native.Context, query quickOpenQuery, count int) {
	q := &a.quickOpen
	t := c.Theme()
	switch {
	case q.root == "":
		native.Text(c, "没有可搜索的工作区").FontSize(12).TextColor(t.TextMuted)
	case q.filesError != "":
		native.Row(c).FillWidth().Gap(8).AlignItems(native.Center).Children(func() {
			native.Text(c, q.filesError).FontSize(12).Grow(1).MinWidth(0).TextColor(t.TextMuted)
			if quietButton(c, "重新索引文件").KeepFocus().Children(func() { native.Text(c, "重试").FontSize(12) }).Clicked() {
				a.loadQuickOpenFiles(true)
			}
		})
	case q.filterCancel != nil:
		native.Text(c, "正在查找文件…").FontSize(12).TextColor(t.TextMuted)
	case count == 0 && strings.TrimSpace(query.name) != "":
		native.Text(c, "没有匹配的文件").FontSize(12).TextColor(t.TextMuted)
	}
}

func (a *App) quickOpenRow(c *native.Context, item quickOpenItem, selected bool, query quickOpenQuery) {
	t := c.Theme()
	rc := c.Key(item.path)
	row := native.ButtonBase(rc).Label("打开 "+item.rel).FillWidth().Radius(6).Padding(6, 8).KeepFocus()
	a.pickerRowFace(t, row, selected)
	row.Children(func() {
		native.Row(rc).FillWidth().AlignItems(native.Center).Gap(8).Children(func() {
			drawFileIcon(rc, item.name, 13, false)
			native.Text(rc, item.name).FontSize(13).SingleLine().Shrink(0)
			native.Text(rc, item.parent).FontSize(11).TextColor(t.TextMuted).SingleLine().Grow(1).MinWidth(0)
		})
	})
	if row.Clicked() {
		a.acceptQuickOpen(item, query)
	}
}
