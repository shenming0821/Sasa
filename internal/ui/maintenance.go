package ui

import (
	"time"

	"github.com/egoist/mygo"
	"github.com/shenming0821/Sasa/internal/agent"
)

type maintenanceState struct {
	wake            chan struct{}
	savePending     bool
	viewSaveOnly    bool
	scrollSaveAfter time.Time
	saveDue         time.Time
	trimmedAt       time.Time
}

func (a *App) updateIfChanged(change func() bool) {
	work := func() {
		if change() {
			a.scheduleSave()
			if a.win != nil {
				a.win.Invalidate()
			}
		}
	}
	if a.dispatch != nil {
		a.dispatch(work)
	} else {
		mygo.RunOnMain(work)
	}
}

func (a *App) scheduleSave() {
	a.scheduleSnapshot(false)
}

func (a *App) scheduleSnapshot(viewOnly bool) {
	a = a.application()
	if a.store != nil && !a.savePending {
		a.savePending = true
		a.viewSaveOnly = viewOnly
		a.saveDue = time.Now().Add(time.Second)
	} else if !viewOnly {
		a.viewSaveOnly = false
	}
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// Let the wheel settle before checkpointing the reading position. Keep a
// bound for other view edits and honor the original deadline for app updates.
func (a *App) snapshotDeadline() time.Time {
	if a.viewSaveOnly && a.scrollSaveAfter.After(a.saveDue) {
		limit := a.saveDue.Add(4 * time.Second)
		if a.scrollSaveAfter.Before(limit) {
			return a.scrollSaveAfter
		}
		return limit
	}
	return a.saveDue
}

func (a *App) maintain(now time.Time) time.Duration {
	a.checkRestartBuild(now)
	if !a.nextUpdateCheck.IsZero() && !now.Before(a.nextUpdateCheck) {
		a.checkPublicUpdate(false)
	}
	storageError := a.storageError
	a.advanceQuit()
	if a.gitQuitPending && !a.hasGitWrites() {
		a.gitQuitPending = false
		mygo.App.Quit()
	}
	a.advanceFileExit()
	a.checkpointFiles()
	a.maintainSessionResources(now)
	if now.Sub(a.trimmedAt) >= 30*time.Second {
		a.trimEditorCaches()
		a.trimmedAt = now
	}
	if d := a.currentFile(); d != nil && d.loaded && d.kind == "file" && now.Sub(d.checkedAt) >= 2*time.Second {
		a.checkFile(d)
	}
	if a.activeWorkspace != "" {
		w := a.workspace(a.activeWorkspace)
		if a.gitWorkspaceVisible(w) && now.Sub(w.gitTime) >= 5*time.Second {
			a.refreshGit(w)
		}
	}
	if !a.projectsLoading && now.Sub(a.projectsRefreshed) >= 30*time.Second && a.canAsync() {
		a.refreshProjects()
	}
	a.maintainTitles(now)
	a.prewarmCompletionSkills()
	a.prewarmModels()
	if a.savePending && !now.Before(a.snapshotDeadline()) {
		a.persist()
	}
	if storageError != a.storageError && a.win != nil {
		a.win.Invalidate()
	}
	if a.anyBusy() && a.win != nil {
		a.win.Invalidate()
	}
	return min(a.maintainBackgroundTerminals(now), a.maintenanceDelay(now))
}

func (a *App) maintenanceDelay(now time.Time) time.Duration {
	delay := 30 * time.Second
	if due, ok := a.nextTitleDue(); ok {
		delay = min(delay, max(100*time.Millisecond, due.Sub(now)))
	}
	if a.anyBusy() {
		delay = time.Second
	}
	if a.savePending {
		delay = min(delay, max(100*time.Millisecond, a.snapshotDeadline().Sub(now)))
	}
	if a.quitStopping || a.fileQuitPending || a.fileExitRequested || a.gitQuitPending {
		delay = min(delay, 250*time.Millisecond)
	}
	for _, d := range a.files {
		if d.dirty() {
			delay = min(delay, 500*time.Millisecond)
			break
		}
	}
	for _, s := range a.sessions {
		if !s.idleReleaseAt.IsZero() && s.canReleaseOpenRuntime() {
			delay = min(delay, max(100*time.Millisecond, s.idleReleaseAt.Sub(now)))
		}
		if s.stopOnClose && !s.open && s.State.Busy {
			delay = min(delay, time.Second)
		}
		if s.canReleaseRuntime() {
			if _, ok := a.forSession(s).sessionBackend().(agent.IdleThreadReleaser); ok {
				delay = min(delay, max(100*time.Millisecond, s.releaseAfter.Sub(now)))
			}
		}
	}
	if d := a.currentFile(); d != nil && d.kind == "file" {
		delay = min(delay, 2*time.Second)
	}
	if w := a.workspaces[a.activeWorkspace]; w != nil && a.gitWorkspaceVisible(w) {
		delay = min(delay, 5*time.Second)
	}
	if !a.restartCheckedAt.IsZero() {
		delay = min(delay, max(100*time.Millisecond, a.restartCheckedAt.Add(installedBuildCheckInterval).Sub(now)))
	}
	return delay
}
