package ui

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	native "github.com/egoist/mygo/ui"
	gitview "github.com/shenming0821/Sasa/internal/git"
	"github.com/shenming0821/Sasa/internal/storage"
)

type gitDecision struct {
	title, detail string
	labels        []string
	actions       []func()
}

type gitArm struct {
	key     string
	reviews []gitview.Review
}

func (armed *gitArm) matches(key string, entries []gitview.Entry) bool {
	if armed == nil || armed.key != key || len(entries) == 0 {
		return false
	}
	return slices.EqualFunc(armed.reviews, entries, func(review gitview.Review, entry gitview.Entry) bool {
		return review.Entry == entry
	})
}

type gitCommitTree struct {
	expanded, loaded, loading bool
	entries                   []gitview.Entry
	err                       string
}

type gitRefPrompt struct {
	hash, name, err string
	tag             bool
}
type gitWorkflow struct {
	gitHistoryLimit    int
	gitHistoryRequest  uint64
	gitHistoryCancel   context.CancelFunc
	gitCommitStats     map[string]*gitCommitStatRead
	gitHistoryAll      bool
	gitGraph           []graphRow
	gitUnpushed        map[string]bool
	gitAncestors       map[string]bool
	gitList            native.ListState
	gitListRow         int
	gitChangesScroll   native.ScrollState
	gitChangesList     native.ListState
	gitChangesRows     []gitChangeListRow
	gitChangesLayout   [3]uint8
	gitChangesPercent  float32
	gitCommitSelection map[string]bool
	gitCommitAnchor    string
	gitCompareSelected string
	gitCompareRequest  uint64
	gitPreview         string
	gitRefPrompt       *gitRefPrompt
	gitCommitDirs      map[string]bool

	gitMessage, gitBusy, gitNotice, gitActionError string
	gitSelection                                   map[string]bool
	gitAnchor                                      string
	gitDecision                                    *gitDecision
	gitArmed                                       *gitArm
	gitRemotes                                     []string
	gitRemote                                      string
	gitOperation                                   string
	gitHistory                                     []gitview.CommitInfo
	gitHistoryLoading, gitHistoryLoaded            bool
	gitHistoryQuiet                                bool
	gitHistorySnapshot                             bool
	gitHistoryMore                                 bool
	gitHistoryError                                string
	gitHistoryRefs                                 string
	gitHistoryRevision                             uint64
	gitCommitTrees                                 map[string]*gitCommitTree
	gitStats                                       map[string]gitview.Review
	gitStatsLoading                                bool
	gitStatsFingerprint                            string
	gitStatsRetry                                  time.Time
	gitGenerating                                  bool
	gitPreparing                                   bool
	gitAfterSave                                   bool
	gitGenerateContext                             context.Context
	gitGenerateCancel                              context.CancelFunc
}

type gitDiffState struct {
	gitConflict                           *gitConflictState
	gitReview                             *gitview.Review
	gitReload                             *gitDiffReload
	gitHunk                               int
	gitHunkJump                           bool
	gitCursorChosen                       [2]bool
	gitInitialCenter                      [2]bool
	gitSplit                              bool
	gitSplitShown                         bool
	gitSyntaxSources                      *[2]diffSyntaxSource
	gitLeft, gitRight                     *native.TextBuffer
	gitLeftScroll                         native.ScrollState
	gitRightScroll                        native.ScrollState
	gitLeftLines, gitRightLines           native.TextLines
	gitLeftHScroll                        native.ScrollState
	gitRightHScroll                       native.ScrollState
	gitSplitWidth                         float32
	gitSplitX, gitSplitY                  float32
	gitRestoreSplitY                      bool
	gitSplitHeader                        float32
	gitSplitAnchor                        [2]int
	gitSplitCaret                         [2]int
	gitSplitFocus                         *[2]int
	gitSplitPendingSelection              *[2]int
	gitSplitPendingSide                   int
	gitFocusSide                          int
	gitCursorSide                         int
	gitRowSelection                       diffLineSelection
	gitSplitWords                         wordMatchCache
	gitCommit                             string
	gitCommitInfo                         gitview.CommitInfo
	gitCommitFiles                        []gitview.Entry
	gitCommitFile                         int
	gitRows                               []diffCodeRow
	gitPairs                              []diffCodePair
	gitRuns                               []diffChangeRun
	gitRunsReady                          bool
	gitRunsGeneration                     uint64
	gitOpenFolds                          map[int]bool
	gitAppliedFolds                       map[int]bool
	gitToggleFold                         *diffFold
	gitFocusFold                          *diffFold
	gitOpenLine                           bool
	gitNote                               string
	gitLeftHighlights, gitRightHighlights []syntaxToken
	gitMidGlow                            map[int]float32
}

func gitKey(group, path string) string { return group + "\x00" + path }

func gitEntries(w *workspacePage, group string) []gitview.Entry {
	return gitEntriesFrom(w.git, group)
}

func gitEntriesFrom(status gitview.Status, group string) []gitview.Entry {
	var entries []gitview.Entry
	for _, e := range status.Entries {
		if group == "冲突" && e.Conflict || group == "更改" && e.Unstaged() || group == "已暂存的更改" && e.Staged() {
			entries = append(entries, e)
		}
	}
	return entries
}

func gitPaths(entries []gitview.Entry, staged bool) []string {
	var paths []string
	for _, e := range entries {
		paths = append(paths, e.Path)
		if staged && e.Original != "" {
			paths = append(paths, e.Original)
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

func isGitIndexAction(label string) bool {
	return label == "暂存" || label == "取消暂存"
}

// isGitCheckAction labels background verification that runs as part of another
// flow; it reports errors but never surfaces progress or completion messages.
func isGitCheckAction(label string) bool {
	return label == "核对撤销范围"
}

func (a *App) gitAction(w *workspacePage, label string, fn func(context.Context) error, done func()) {
	if w.gitBusy != "" || w.gitPreparing || a.gitQuitPending && !w.gitAfterSave || a.quitStopping || a.fileQuitPending || !a.canAsync() {
		return
	}
	a.cancelGitRefresh(w)
	w.gitRevision++
	w.gitDirty = true
	a.cancelGitHistory(w)
	w.gitBusy, w.gitActionError, w.gitNotice = label, "", ""
	indexOnly := isGitIndexAction(label)
	ctx, cancel := a.projectContext(2 * time.Minute)
	a.runGitTaskContext(ctx, func() {
		defer cancel()
		var status gitview.Status
		var revision string
		var statusErr error
		err := ctx.Err()
		if err == nil {
			err = fn(ctx)
		}
		if indexOnly {
			status, revision, statusErr = gitview.ReadSnapshot(ctx, w.root)
		}
		a.update(func() {
			w.gitBusy = ""
			if err != nil {
				w.gitActionError = label + "失败：" + err.Error()
			} else {
				if !indexOnly && !isGitCheckAction(label) {
					w.gitNotice = label + "完成"
				}
				if !isGitCheckAction(label) {
					w.gitSelection = nil
					w.gitArmed = nil
				}
				if done != nil {
					done()
				}
			}
			if indexOnly {
				if statusErr != nil {
					w.gitError = statusErr.Error()
					a.refreshGit(w)
				} else {
					a.applyGitSnapshot(w, status, revision, true)
				}
				return
			}
			w.gitStatsFingerprint = ""
			a.invalidateBranchCatalog(w.root)
			a.refreshGit(w)
			for _, d := range a.files {
				if d.root == w.root && d.kind == "file" && d.loaded {
					a.checkFile(d)
				}
			}
			if !a.projectsLoading {
				a.refreshProjects()
			}
		})
	})
}

func (a *App) gitWithSavedFiles(w *workspacePage, paths []string, next func()) {
	var dirty []*filePage
	var names []string
	for _, d := range a.files {
		if d.root != w.root || !d.dirty() {
			continue
		}
		rel, _ := filepath.Rel(w.root, d.path)
		if paths == nil || slices.Contains(paths, rel) {
			dirty = append(dirty, d)
			names = append(names, rel)
		}
	}
	if len(dirty) == 0 {
		next()
		return
	}
	var saveNext func(int)
	saveNext = func(i int) {
		if i == len(dirty) {
			w.gitPreparing = false
			w.gitAfterSave = true
			next()
			w.gitAfterSave = false
			return
		}
		d := dirty[i]
		if a.files[d.id] != d {
			w.gitPreparing = false
			w.gitActionError = names[i] + " 已关闭，请重新执行 Git 操作"
			return
		}
		if !d.dirty() {
			saveNext(i + 1)
			return
		}
		a.saveFile(d, false, false, func(ok bool) {
			if ok && !d.dirty() {
				saveNext(i + 1)
			} else {
				w.gitPreparing = false
				w.gitActionError = "文件未成功保存，Git 操作尚未执行"
			}
		})
	}
	w.gitDecision = &gitDecision{
		title:   "这些文件有未保存编辑",
		detail:  strings.Join(names, "\n") + "\n保存不会自动更新已有暂存内容。",
		labels:  []string{"取消", "使用磁盘版本", "保存后继续"},
		actions: []func(){nil, next, func() { w.gitPreparing = true; saveNext(0) }},
	}
}

func (a *App) gitStage(w *workspacePage, entries []gitview.Entry, staged, all bool) {
	if len(entries) == 0 || w.gitBusy != "" {
		return
	}
	paths := gitPaths(entries, staged)
	if staged {
		a.gitAction(w, "取消暂存", func(ctx context.Context) error { return gitview.Unstage(ctx, w.root, paths) }, func() {
			gitMoveStats(w.gitStats, entries, true)
		})
		return
	}
	a.gitWithSavedFiles(w, paths, func() {
		a.gitAction(w, "暂存", func(ctx context.Context) error {
			if all {
				status, err := gitview.Read(ctx, w.root)
				if err != nil {
					return err
				}
				entries = gitEntriesFrom(status, "更改")
				paths = gitPaths(entries, false)
				if len(paths) == 0 {
					return nil
				}
			}
			for _, entry := range entries {
				if entry.Conflict {
					if err := gitview.MarkResolved(ctx, w.root, entry.Path); err != nil {
						return err
					}
				}
			}
			return gitview.Stage(ctx, w.root, paths)
		}, func() {
			gitMoveStats(w.gitStats, entries, false)
		})
	})
}

// gitMoveStats carries line counts across an index-only action so they stay
// visible until the async recount lands. A count moves only when the displayed
// diff is provably unchanged: staging a file without staged changes turns its
// worktree diff into the index diff, and unstaging a file without unstaged
// changes turns its index diff into the worktree diff. Anything else drops
// the stale key and lets the recount fill it in.
func gitMoveStats(stats map[string]gitview.Review, entries []gitview.Entry, unstage bool) {
	if stats == nil {
		return
	}
	for _, e := range entries {
		from, to, same := "false", "true", !e.Staged()
		if unstage {
			from, to, same = "true", "false", !e.Unstaged()
		}
		if e.Original != "" {
			same = false
		}
		fromKey, toKey := gitKey(from, e.Path), gitKey(to, e.Path)
		if stat, ok := stats[fromKey]; ok && same {
			stats[toKey] = stat
		} else {
			delete(stats, toKey)
		}
		delete(stats, fromKey)
	}
}

func (a *App) gitCommitChanges(w *workspacePage, all bool) {
	if strings.TrimSpace(w.gitMessage) == "" || w.gitBusy != "" {
		return
	}
	message := w.gitMessage
	paths := gitPaths(gitEntries(w, "更改"), false)
	if all && len(paths) == 0 {
		return
	}
	a.gitWithSavedFiles(w, nil, func() {
		var hash string
		a.gitAction(w, "提交", func(ctx context.Context) error {
			if all {
				status, err := gitview.Read(ctx, w.root)
				if err != nil {
					return err
				}
				paths := gitPaths(gitEntriesFrom(status, "更改"), false)
				if len(paths) > 0 {
					if err := gitview.Stage(ctx, w.root, paths); err != nil {
						return err
					}
				}
			}
			var err error
			hash, err = gitview.Commit(ctx, w.root, message)
			return err
		}, func() {
			w.gitNotice = "已提交 " + hash[:min(8, len(hash))] + " · " + strings.SplitN(message, "\n", 2)[0]
			if w.gitMessage == message {
				w.gitMessage = ""
			}
		})
	})
}

func (a *App) gitChosen(w *workspacePage, group string, entry gitview.Entry) []gitview.Entry {
	if !w.gitSelection[gitKey(group, entry.Path)] {
		return []gitview.Entry{entry}
	}
	var result []gitview.Entry
	for _, e := range gitEntries(w, group) {
		if w.gitSelection[gitKey(group, e.Path)] {
			result = append(result, e)
		}
	}
	return result
}

func (a *App) gitSelect(w *workspacePage, group string, entry gitview.Entry, mods native.Modifiers) bool {
	key := gitKey(group, entry.Path)
	if w.gitSelection == nil {
		w.gitSelection = map[string]bool{}
	}
	if mods&native.Shift != 0 {
		entries := gitEntries(w, group)
		first, last := -1, -1
		for i, e := range entries {
			if gitKey(group, e.Path) == w.gitAnchor {
				first = i
			}
			if e.Path == entry.Path {
				last = i
			}
		}
		if first < 0 {
			first = last
		}
		for i := min(first, last); i >= 0 && i <= max(first, last); i++ {
			w.gitSelection[gitKey(group, entries[i].Path)] = true
		}
		return false
	}
	if mods&(native.Cmd|native.Ctrl) != 0 {
		w.gitSelection[key] = !w.gitSelection[key]
		w.gitAnchor = key
		return false
	}
	w.gitSelection = map[string]bool{key: true}
	w.gitAnchor = key
	return true
}

const gitHistoryPage = 50

func (w *workspacePage) invalidateGitHistory() {
	w.gitHistoryLoaded = false
	w.gitHistoryError = ""
	w.gitHistoryRevision++
}

func (a *App) gitLoadHistory(w *workspacePage, more bool) {
	a.gitReadHistory(w, more, false)
}

func (a *App) gitReadHistory(w *workspacePage, more, quiet bool) {
	if w.gitHistoryLoading || !a.canAsync() || w.gitBusy != "" {
		return
	}
	limit := max(w.gitHistoryLimit, gitHistoryPage)
	if more {
		limit = max(w.gitHistoryLimit, gitHistoryPage) + gitHistoryPage
	}
	all := a.preferences.CommitsAllBranches
	w.gitHistoryLoading = true
	w.gitHistoryQuiet = quiet
	w.gitHistoryRequest++
	request := w.gitHistoryRequest
	revision := w.gitHistoryRevision
	ctx, cancel := a.projectContext(15 * time.Second)
	w.gitHistoryCancel = cancel
	a.runGitTaskContext(ctx, func() {
		defer cancel()
		items, err := gitview.ReadHistory(ctx, w.root, limit, all)
		unpushed := map[string]bool{}
		ancestors := map[string]bool{}
		if err == nil {
			unpushed, _ = gitview.UnpushedCommits(ctx, w.root)
			current, e := gitview.ReadHistory(ctx, w.root, limit, false)
			if e == nil {
				for _, cm := range current {
					ancestors[cm.Hash] = true
				}
			}
		}
		a.update(func() {
			if w.gitHistoryRequest != request || a.preferences.CommitsAllBranches != all {
				return
			}
			w.gitHistoryLoading = false
			w.gitHistoryCancel = nil
			w.gitHistoryLoaded = w.gitHistoryRevision == revision
			if err != nil {
				if w.gitHistoryLoaded {
					w.gitHistoryError = err.Error()
				}
				return
			}
			w.gitHistoryError = ""
			w.gitHistorySnapshot = true
			if w.gitHistoryAll != all {
				w.gitList.ScrollTo(0, native.Start)
				w.gitListRow = 0
			}
			w.gitHistoryAll = all
			w.gitHistory = items
			w.gitHistoryLimit = limit
			w.gitHistoryMore = len(items) >= limit
			w.gitGraph = layoutGraph(items)
			w.gitUnpushed = unpushed
			w.gitAncestors = ancestors
			trees := map[string]*gitCommitTree{}
			selection := map[string]bool{}
			for _, cm := range items {
				if tree := w.gitCommitTrees[cm.Hash]; tree != nil {
					trees[cm.Hash] = tree
				}
				if w.gitCommitSelection[cm.Hash] {
					selection[cm.Hash] = true
				}
			}
			w.gitCommitTrees = trees
			w.gitCommitSelection = selection
		})
	})
}
func (a *App) gitToggleAllBranches(w *workspacePage) {
	a.preferences.CommitsAllBranches = !a.preferences.CommitsAllBranches
	if err := a.persist(); err != nil {
		a.preferences.CommitsAllBranches = !a.preferences.CommitsAllBranches
		w.gitActionError = "保存 COMMITS 设置失败：" + err.Error()
		return
	}
	for _, other := range a.workspaces {
		a.cancelGitHistory(other)
		other.invalidateGitHistory()
		other.gitHistoryLimit = gitHistoryPage
	}
	a.gitLoadHistory(w, false)
}

func (a *App) gitToggleCommitTree(w *workspacePage) {
	a.preferences.CommitsTree = !a.preferences.CommitsTree
	if err := a.persist(); err != nil {
		a.preferences.CommitsTree = !a.preferences.CommitsTree
		w.gitActionError = "保存 COMMITS 设置失败：" + err.Error()
	}
}

func (a *App) gitLoadCommitTree(w *workspacePage, info gitview.CommitInfo, tree *gitCommitTree) {
	if tree.loading || tree.loaded || !a.canAsync() {
		return
	}
	tree.loading, tree.err = true, ""
	ctx, cancel := a.projectContext(5 * time.Second)
	a.runGitTaskContext(ctx, func() {
		defer cancel()
		entries, err := gitview.CommitFiles(ctx, w.root, info.Hash)
		a.update(func() {
			if w.gitCommitTrees[info.Hash] != tree {
				return
			}
			tree.loading = false
			if err != nil {
				tree.err = err.Error()
				return
			}
			tree.entries, tree.loaded = entries, true
		})
	})
}

func gitCommitLabel(hash string) string {
	if from, to, ok := strings.Cut(hash, ".."); ok {
		return from[:min(7, len(from))] + " → " + to[:min(7, len(to))]
	}
	return "提交 " + hash[:min(7, len(hash))]
}

func (a *App) gitOpenCommit(w *workspacePage, info gitview.CommitInfo, path ...string) {
	id := "commit-" + w.root + "-" + info.Hash
	if w.gitPreview == id {
		w.gitPreview = ""
	}
	if a.files == nil {
		a.files = map[string]*filePage{}
	}
	d := a.files[id]
	if d == nil {
		d = &filePage{id: id, root: w.root, path: filepath.Join(w.root, gitCommitLabel(info.Hash)), kind: "diff", compare: "提交 " + info.Hash, gitDiffState: gitDiffState{gitCommit: info.Hash, gitSplit: a.diffViewSplit()}}
		a.files[id] = d
		a.tabs = append(a.tabs, storage.Tab{ID: id, Kind: "diff", Workspace: w.root, Path: d.path, Compare: d.compare})
	}
	a.selectFile(d)
	d.gitCommitInfo = info
	if len(path) > 0 {
		a.cancelFileRead(d)
	}
	a.gitLoadCommit(d, info, path...)
}

func (a *App) gitLoadCommit(d *filePage, info gitview.CommitInfo, path ...string) {
	if d.loading || !a.canAsync() {
		return
	}
	d.loading = true
	fileIndex := d.gitCommitFile
	ctx, cancel := a.projectContext(5 * time.Second)
	d.readContext, d.readCancel = ctx, cancel
	a.runGitTaskContext(ctx, func() {
		defer cancel()
		entries, err := gitview.CommitFiles(ctx, d.root, info.Hash)
		var text string
		selected := min(max(0, fileIndex), max(0, len(entries)-1))
		if err == nil && len(path) > 0 {
			selected = slices.IndexFunc(entries, func(entry gitview.Entry) bool { return entry.Path == path[0] })
			if selected < 0 {
				err = fmt.Errorf("此提交不包含文件 %s", path[0])
			}
		}
		if err == nil && len(entries) > 0 {
			text, err = gitview.CommitDiff(ctx, d.root, info.Hash, entries[selected])
		}
		review := gitview.ParsePatch(text)
		if err == nil && len(entries) > 0 {
			base := info.Hash + "^:"
			if from, _, ok := strings.Cut(info.Hash, ".."); ok {
				base = from + ":"
			}
			gitview.ReadReviewBase(ctx, d.root, base, entries[selected], &review)
			review.Entry = entries[selected]
		}
		a.update(func() {
			if a.files[d.id] != d || d.readContext != ctx {
				return
			}
			d.loading, d.readContext, d.readCancel = false, nil, nil
			if err != nil {
				d.err = err.Error()
				return
			}
			d.gitCommitFiles, d.gitCommitInfo, d.gitCommitFile = entries, info, selected
			if text == "" {
				text = "此提交没有文件差异"
			}
			a.gitSetDiffText(d, text, &review)
		})
	})
}

func (a *App) gitSetDiffText(d *filePage, text string, review *gitview.Review) {
	d.err = ""
	previous := d.gitReview
	d.gitReview = review
	if review != nil && (!d.loaded || previous == nil || previous.Entry.Path != review.Entry.Path) {
		d.gitHunk = 0
		d.gitInitialCenter = [2]bool{len(review.Hunks) > 0, len(review.Hunks) > 0}
		if previous != nil && previous.Entry.Path != review.Entry.Path {
			d.anchor, d.caret, d.pendingSelection = 0, 0, nil
			d.gitSplitAnchor, d.gitSplitCaret = [2]int{}, [2]int{}
			d.gitSplitPendingSelection = nil
		}
	}
	sameReview := previous != nil && review != nil && previous.Entry.Path == review.Entry.Path &&
		previous.Patch == review.Patch && previous.BeforeText == review.BeforeText && previous.BeforeKnown == review.BeforeKnown
	if sameReview && d.loaded && d.buffer != nil && maps.Equal(d.gitAppliedFolds, d.gitOpenFolds) {
		return
	}
	if !sameReview {
		d.gitHunkJump, d.gitCursorChosen = false, [2]bool{}
		d.gitSyntaxSources = nil
		d.gitOpenFolds, d.gitToggleFold = nil, nil
		d.gitFocusFold, d.gitOpenLine = nil, false
	}
	d.rebuildDiffRows()
	if len(d.gitRows) > 0 {
		text = diffRowsText(d.gitRows)
	} else if review != nil && review.Binary {
		text = "二进制文件内容发生变化"
	} else if review != nil && strings.HasPrefix(text, "diff --git ") {
		text = "文件路径、权限或类型发生变化，无文本内容差异"
	}
	if sameReview && d.loaded && d.buffer != nil && d.buffer.String() == text {
		return
	}
	d.cancelEditorHighlight()
	d.cancelEditorWidth()
	d.contentWidth, d.highlightVersion = 0, 0
	d.highlightWindow = editorHighlightWindow{}
	// Keep the shared scroll range until the replacement text is measured.
	if previous == nil || review == nil || previous.Entry.Path != review.Entry.Path {
		d.gitSplitWidth = 0
		d.gitSplitX, d.gitLeftHScroll.X, d.gitRightHScroll.X = 0, 0, 0
	}
	d.highlights = nil
	d.gitLeftHighlights, d.gitRightHighlights = nil, nil
	d.buffer = native.NewTextBuffer(text)
	d.file.Path, d.file.Text, d.file.Reason = d.path, text, "只读差异"
	d.observed = d.buffer.Snapshot()
	d.loaded, d.resync = true, true
	d.gitLeft, d.gitRight = nil, nil
	d.gitSplitPendingSelection = nil
	d.gitLeftLines, d.gitRightLines = native.TextLines{}, native.TextLines{}
	d.wordMatchCache, d.gitSplitWords = wordMatchCache{}, wordMatchCache{}
}

func (a *App) gitRefreshStats(w *workspacePage) {
	if w.gitStatsLoading || w.gitLoading || w.gitStatsFingerprint == w.gitFingerprint ||
		time.Now().Before(w.gitStatsRetry) || !a.canAsync() || w.gitBusy != "" {
		return
	}
	w.gitStatsLoading = true
	fingerprint := w.gitFingerprint
	revision := w.gitRevision
	entries := slices.Clone(w.git.Entries)
	ctx, cancel := a.projectContext(10 * time.Second)
	a.runGitTaskContext(ctx, func() {
		defer cancel()
		worktree, index, err := gitview.ChangeStats(ctx, w.root, entries)
		stats := make(map[string]gitview.Review, len(worktree)+len(index))
		for _, entry := range entries {
			if entry.Submodule {
				continue
			}
			if stat, ok := worktree[entry.Path]; ok && entry.Unstaged() {
				stats[gitKey("false", entry.Path)] = stat
			}
			if stat, ok := index[entry.Path]; ok && entry.Staged() {
				stats[gitKey("true", entry.Path)] = stat
			}
		}
		a.updateView(func() {
			w.gitStatsLoading = false
			if w.gitRevision == revision && w.gitFingerprint == fingerprint {
				if err == nil {
					w.gitStats, w.gitStatsFingerprint = stats, fingerprint
				} else {
					w.gitStatsRetry = time.Now().Add(10 * time.Second)
				}
			}
		})
	})
}

func (a *App) hasGitWrites() bool {
	if a.worktreeCreate != nil && a.worktreeCreate.busy {
		return true
	}
	for _, w := range a.workspaces {
		if w.gitBusy != "" || w.gitPreparing {
			return true
		}
	}
	return false
}

func (a *App) cancelGitHistory(w *workspacePage) {
	if w.gitHistoryCancel != nil {
		w.gitHistoryCancel()
		w.gitHistoryCancel = nil
	}
	w.gitHistoryRequest++
	w.gitHistoryLoading = false
}
