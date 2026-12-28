package codex

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/attachment"
)

const appServerIdleTimeout = 2 * time.Minute

// Runtime keeps one backend and event stream across intentional app-server exits.
// An unexpected exit still reports a disconnect so in-flight turns can be verified.
type Runtime struct {
	executable, cwd string
	ctx             context.Context
	cancel          context.CancelFunc
	close           sync.Once
	probes          sync.WaitGroup
	events          chan Event

	// The gate serializes starting, probing, and stopping a generation. RPCs
	// hold a lease, so an idle probe cannot run between requests in an operation.
	gate       chan struct{}
	current    *Client
	stopRelay  context.CancelFunc
	relayDone  chan struct{}
	users      int
	idleTimer  *time.Timer
	generation uint64
	probeSoon  bool
}

func StartRuntime(ctx context.Context, executable, cwd string) (*Runtime, error) {
	lifetime, cancel := context.WithCancel(ctx)
	r := &Runtime{
		executable: executable, cwd: cwd, ctx: lifetime, cancel: cancel,
		events: make(chan Event), gate: make(chan struct{}, 1),
	}
	if _, err := r.acquire(ctx); err != nil {
		r.Close()
		return nil, err
	}
	r.release(false)
	return r, nil
}

func (r *Runtime) acquire(ctx context.Context) (*Client, error) {
	select {
	case r.gate <- struct{}{}:
		defer func() { <-r.gate }()
	case <-r.ctx.Done():
		return nil, r.ctx.Err()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.current == nil {
		startCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		stop := context.AfterFunc(r.ctx, cancel)
		client, err := Start(startCtx, r.executable, r.cwd)
		stop()
		cancel()
		if err != nil {
			return nil, err
		}
		relayCtx, stopRelay := context.WithCancel(r.ctx)
		done := make(chan struct{})
		r.current, r.stopRelay, r.relayDone = client, stopRelay, done
		go func() {
			defer close(done)
			for {
				select {
				case <-relayCtx.Done():
					return
				case event, ok := <-client.Events():
					if !ok {
						return
					}
					select {
					case r.events <- event:
					case <-relayCtx.Done():
						return
					}
				}
			}
		}()
	}
	r.stopIdleTimer()
	r.users++
	return r.current, nil
}

func (r *Runtime) release(probeSoon bool) {
	r.gate <- struct{}{}
	defer func() { <-r.gate }()
	r.users--
	r.probeSoon = r.probeSoon || probeSoon
	if r.users == 0 && r.ctx.Err() == nil {
		delay := appServerIdleTimeout
		if r.probeSoon {
			// Give Codex time to process the unsubscribe and close the thread.
			delay = 250 * time.Millisecond
		}
		r.probeSoon = false
		r.scheduleIdleProbe(delay)
	}
}

func (r *Runtime) stopIdleTimer() {
	if r.idleTimer != nil {
		r.idleTimer.Stop()
		r.idleTimer = nil
	}
}

func (r *Runtime) scheduleIdleProbe(delay time.Duration) {
	r.generation++
	generation := r.generation
	r.idleTimer = time.AfterFunc(delay, func() { r.parkIfIdle(generation) })
}

func (r *Runtime) parkIfIdle(generation uint64) {
	r.gate <- struct{}{}
	defer func() { <-r.gate }()
	if r.idleTimer == nil || r.generation != generation || r.users != 0 || r.ctx.Err() != nil {
		return
	}
	r.idleTimer = nil
	client := r.current
	select {
	case <-client.done:
		return
	default:
	}
	ctx, cancel := context.WithTimeout(r.ctx, 3*time.Second)
	defer cancel()
	var loaded struct {
		Data       []string `json:"data"`
		NextCursor *string  `json:"nextCursor"`
	}
	err := client.Call(ctx, "thread/loaded/list", map[string]int{"limit": 1}, &loaded)
	client.mu.Lock()
	pending := len(client.server) != 0
	client.mu.Unlock()
	if err != nil || loaded.Data == nil || len(loaded.Data) != 0 || loaded.NextCursor != nil || pending {
		r.scheduleIdleProbe(appServerIdleTimeout)
		return
	}
	// Stop forwarding before intentional EOF, and reap before opening a new
	// generation. On real disconnection the relay remains in place.
	select {
	case <-client.done:
		return
	default:
		r.stopCurrent()
	}
}

func (r *Runtime) stopCurrent() {
	if r.current != nil {
		r.stopRelay()
		r.current.Close()
		<-r.relayDone
		r.current = nil
	}
}

func (r *Runtime) Close() {
	r.close.Do(func() {
		r.cancel()
		r.gate <- struct{}{}
		defer func() { <-r.gate }()
		r.stopIdleTimer()
		r.stopCurrent()
		r.probes.Wait()
		close(r.events)
	})
}

func (r *Runtime) Events() <-chan Event { return r.events }

func withClient[T any](ctx context.Context, r *Runtime, call func(*Client) (T, error)) (T, error) {
	client, err := r.acquire(ctx)
	if err != nil {
		var zero T
		return zero, &agent.NotSubmittedError{Err: err}
	}
	defer r.release(false)
	return call(client)
}

func withProbe[T any](ctx context.Context, r *Runtime, call func(context.Context) (T, error)) (T, error) {
	var zero T
	select {
	case r.gate <- struct{}{}:
	case <-r.ctx.Done():
		return zero, r.ctx.Err()
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	err := r.ctx.Err()
	if err == nil {
		r.probes.Add(1)
	}
	<-r.gate
	if err != nil {
		return zero, err
	}
	defer r.probes.Done()
	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	return call(probeCtx)
}

func (r *Runtime) ReleaseIdleThread(ctx context.Context, id string) (bool, error) {
	client, err := r.acquire(ctx)
	if err != nil {
		return false, err
	}
	released, err := client.ReleaseIdleThread(ctx, id)
	r.release(released && err == nil)
	return released, err
}

func (r *Runtime) StartThread(ctx context.Context, cwd string) (Thread, error) {
	return withClient(ctx, r, func(c *Client) (Thread, error) { return c.StartThread(ctx, cwd) })
}

func (r *Runtime) Send(ctx context.Context, id, text string) (Turn, error) {
	return r.SendWithOptions(ctx, id, text, nil, nil, agent.TurnOptions{})
}

func (r *Runtime) SendWithImages(ctx context.Context, id, text string, skills []Skill, images []attachment.Image) (Turn, error) {
	return r.SendWithOptions(ctx, id, text, skills, images, agent.TurnOptions{})
}

func (r *Runtime) SendWithModel(ctx context.Context, id, text string, skills []Skill, images []attachment.Image, model string) (Turn, error) {
	return r.SendWithOptions(ctx, id, text, skills, images, agent.TurnOptions{Model: model})
}

func (r *Runtime) SendWithOptions(ctx context.Context, id, text string, skills []Skill, images []attachment.Image, options agent.TurnOptions) (Turn, error) {
	return withClient(ctx, r, func(c *Client) (Turn, error) {
		return c.SendWithOptions(ctx, id, text, skills, images, options)
	})
}

func (r *Runtime) Interrupt(ctx context.Context, thread, turn string) error {
	_, err := withClient(ctx, r, func(c *Client) (struct{}, error) {
		return struct{}{}, c.Interrupt(ctx, thread, turn)
	})
	return err
}

func (r *Runtime) Steer(ctx context.Context, thread, turn, message, text string, skills []Skill, images []attachment.Image) error {
	_, err := withClient(ctx, r, func(c *Client) (struct{}, error) {
		return struct{}{}, c.Steer(ctx, thread, turn, message, text, skills, images)
	})
	return err
}

func (r *Runtime) ResumeThread(ctx context.Context, id string) (ResumedThread, error) {
	return withClient(ctx, r, func(c *Client) (ResumedThread, error) { return c.ResumeThread(ctx, id) })
}

func (r *Runtime) ListTurns(ctx context.Context, id string, cursor *string) (TurnsPage, error) {
	return withClient(ctx, r, func(c *Client) (TurnsPage, error) { return c.ListTurns(ctx, id, cursor) })
}

func (r *Runtime) ListThreads(ctx context.Context, cursor *string) (ThreadsPage, error) {
	return withClient(ctx, r, func(c *Client) (ThreadsPage, error) { return c.ListThreads(ctx, cursor) })
}

func (r *Runtime) MissingHistoryThreads(ctx context.Context, ids []string) ([]ThreadMeta, error) {
	return withClient(ctx, r, func(c *Client) ([]ThreadMeta, error) {
		return c.MissingHistoryThreads(ctx, ids)
	})
}

func (r *Runtime) ReadThread(ctx context.Context, id string) (json.RawMessage, error) {
	return withClient(ctx, r, func(c *Client) (json.RawMessage, error) { return c.ReadThread(ctx, id) })
}

func (r *Runtime) ReadThreadMeta(ctx context.Context, id string) (ThreadMeta, error) {
	return withClient(ctx, r, func(c *Client) (ThreadMeta, error) { return c.ReadThreadMeta(ctx, id) })
}

func (r *Runtime) ForkThread(ctx context.Context, id string) (ResumedThread, error) {
	return withClient(ctx, r, func(c *Client) (ResumedThread, error) { return c.ForkThread(ctx, id) })
}

func (r *Runtime) RespondHistory(ctx context.Context, id string) (agent.RecoveryResult, error) {
	return withClient(ctx, r, func(c *Client) (agent.RecoveryResult, error) { return c.RespondHistory(ctx, id) })
}

func (r *Runtime) EditHistory(ctx context.Context, thread, turn, message string) (agent.HistoryEdit, error) {
	return withClient(ctx, r, func(c *Client) (agent.HistoryEdit, error) {
		return c.EditHistory(ctx, thread, turn, message)
	})
}

func (r *Runtime) CompactThread(ctx context.Context, id string) error {
	_, err := withClient(ctx, r, func(c *Client) (struct{}, error) { return struct{}{}, c.CompactThread(ctx, id) })
	return err
}

// currentClient observes the active process without starting an app server or
// resetting its idle timer. Client.Call handles closure during the request.
func (r *Runtime) currentClient(ctx context.Context) (*Client, error) {
	select {
	case r.gate <- struct{}{}:
	case <-r.ctx.Done():
		return nil, r.ctx.Err()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	client := r.current
	<-r.gate
	return client, nil
}

func (r *Runtime) SamplePromptSuggestion(ctx context.Context, threadID, turnID string) (string, error) {
	client, err := r.currentClient(ctx)
	if err != nil || client == nil {
		return "", err
	}
	return client.SamplePromptSuggestion(ctx, threadID, turnID)
}

func (r *Runtime) ListBackgroundTerminals(ctx context.Context, id string) ([]agent.BackgroundTerminal, error) {
	client, err := r.currentClient(ctx)
	if err != nil || client == nil {
		return nil, err
	}
	return client.ListBackgroundTerminals(ctx, id)
}

func (r *Runtime) TerminateBackgroundTerminal(ctx context.Context, id, processID string) error {
	_, err := withClient(ctx, r, func(c *Client) (struct{}, error) {
		return struct{}{}, c.TerminateBackgroundTerminal(ctx, id, processID)
	})
	return err
}

func (r *Runtime) Respond(id json.RawMessage, result any) error {
	ctx, cancel := agent.RequestContext()
	defer cancel()
	_, err := withClient(ctx, r, func(c *Client) (struct{}, error) { return struct{}{}, c.Respond(id, result) })
	return err
}

func (r *Runtime) ListSkills(ctx context.Context, cwd string) ([]SkillsEntry, error) {
	return r.readSkills(ctx, cwd, false)
}

func (r *Runtime) ReloadSkills(ctx context.Context, cwd string) ([]SkillsEntry, error) {
	return r.readSkills(ctx, cwd, true)
}

func (r *Runtime) readSkills(ctx context.Context, cwd string, force bool) ([]SkillsEntry, error) {
	// Maintenance refreshes catalogs without waking the conversation server.
	return withProbe(ctx, r, func(ctx context.Context) ([]SkillsEntry, error) {
		return withTemporaryClient(ctx, r.executable, r.cwd, func(c *Client) ([]SkillsEntry, error) {
			return c.listSkills(ctx, cwd, force)
		})
	})
}

func (r *Runtime) DefaultModel(ctx context.Context, cwd string) (string, error) {
	return r.DefaultModelWithCatalog(ctx, cwd, nil)
}

func (r *Runtime) DefaultModelWithCatalog(ctx context.Context, cwd string, models []Model) (string, error) {
	return withProbe(ctx, r, func(ctx context.Context) (string, error) {
		return withTemporaryClient(ctx, r.executable, r.cwd, func(c *Client) (string, error) {
			return c.DefaultModelWithCatalog(ctx, cwd, models)
		})
	})
}

func (r *Runtime) ListModels(ctx context.Context) ([]Model, error) {
	return withProbe(ctx, r, func(ctx context.Context) ([]Model, error) {
		return listModelsWithProcess(ctx, r.executable, r.cwd)
	})
}

func (r *Runtime) GenerateCommitMessage(ctx context.Context, prompt string) (string, error) {
	return withProbe(ctx, r, func(ctx context.Context) (string, error) {
		return generateCommitMessage(ctx, r.executable, prompt)
	})
}

func (r *Runtime) Capabilities() agent.Capabilities { return codexCapabilities() }
