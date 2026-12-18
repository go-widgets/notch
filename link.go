package notch

import (
	"context"
	"errors"
	"sync"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"github.com/go-macos/notchd/client"
)

// link is the connection to notchd: one goroutine that dials, registers a
// session, keeps what the application wants on the ears applied, relays the
// session's events, and starts over when the daemon goes away. It never touches
// the view-model; everything it reports goes through post, which the model
// points at an mvvm.Queue.
type link struct {
	cfg  Config
	post func(func())

	onStatus func(Status, string)
	onEvent  func(Event)
	onError  func(error)

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	kick   chan struct{}

	mu    sync.Mutex
	sess  *client.Session
	want  [2]Ear
	dirty [2]bool
}

func newLink(cfg Config, post func(func())) *link {
	ctx, cancel := context.WithCancel(context.Background())
	// Whatever a stopped link still has queued is dropped when the queue runs
	// it: after Close the model must not leave Stopped nor call back.
	gated := func(f func()) {
		post(func() {
			if ctx.Err() == nil {
				f()
			}
		})
	}
	return &link{cfg: cfg, post: gated, ctx: ctx, cancel: cancel, done: make(chan struct{}), kick: make(chan struct{}, 1)}
}

// setEar records the wanted state of one ear and wakes the loop. Latest wins:
// two quick calls make one request.
func (l *link) setEar(side Side, e Ear) {
	l.mu.Lock()
	l.want[side], l.dirty[side] = e, true
	l.mu.Unlock()
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

func (l *link) session() *client.Session {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sess
}

func (l *link) setSession(s *client.Session) {
	l.mu.Lock()
	l.sess = s
	l.mu.Unlock()
}

func (l *link) run(c *client.Client) {
	defer close(l.done)
	backoff := l.cfg.RetryMin
	for l.ctx.Err() == nil {
		l.status(Connecting, "")
		s, err := l.connect(c)
		if err != nil {
			l.status(Unavailable, err.Error())
			l.sleep(backoff) // returns at once on a stopped link; the loop ends
			backoff = min(backoff*2, l.cfg.RetryMax)
			continue
		}
		backoff = l.cfg.RetryMin
		l.setSession(s)
		// A new session starts empty: what the application wants is re-sent.
		l.mu.Lock()
		for i := range l.want {
			l.dirty[i] = !l.want[i].IsZero()
		}
		l.mu.Unlock()
		l.status(Attached, "")
		l.serve(s)
		l.setSession(nil)
		l.closeSession(s)
		// A stopped link posts nothing that is run (see newLink), and sleep
		// returns at once on a stopped one: the loop condition ends the run.
		l.status(Unavailable, "the connection to notchd was lost")
		l.sleep(backoff)
	}
}

// closeSession removes what the session showed, waiting at most CallTimeout:
// Session.Close has no deadline of its own, and a wedged daemon must not wedge
// the application's shutdown.
func (l *link) closeSession(s *client.Session) {
	d := make(chan struct{})
	go func() { _ = s.Close(); close(d) }()
	t := time.NewTimer(l.cfg.CallTimeout)
	defer t.Stop()
	select {
	case <-d:
	case <-t.C:
	}
}

func (l *link) status(s Status, reason string) {
	l.post(func() { l.onStatus(s, reason) })
}

// sleep waits d, or until the link is stopped.
func (l *link) sleep(d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-l.ctx.Done():
	}
}

type registered struct {
	s   *client.Session
	err error
}

// connect registers a session, giving up after DialTimeout. Register waits for
// the event stream's first message with no deadline of its own, so a daemon
// that accepts and then says nothing would hang it: it runs on its own
// goroutine, and a session that arrives after we stopped waiting is closed.
func (l *link) connect(c *client.Client) (*client.Session, error) {
	ctx, cancel := context.WithTimeout(l.ctx, l.cfg.DialTimeout)
	ch := make(chan registered, 1)
	go func() {
		s, err := c.Register(ctx, l.cfg.App, client.Icon{PNG: l.cfg.Icon.PNG, Symbol: l.cfg.Icon.Symbol})
		cancel()
		ch <- registered{s, err}
	}()
	t := time.NewTimer(l.cfg.DialTimeout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.s, r.err
	case <-t.C:
		go closeLate(ch)
		return nil, errors.New("notchd did not answer in time")
	case <-l.ctx.Done():
		go closeLate(ch)
		return nil, l.ctx.Err()
	}
}

// closeLate closes the session of an attempt nobody waits for any more.
func closeLate(ch <-chan registered) {
	if r := <-ch; r.s != nil {
		_ = r.s.Close()
	}
}

// serve returns when the session has ended or the link is stopped.
func (l *link) serve(s *client.Session) {
	if !l.flush(s) {
		return
	}
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-l.kick:
			if !l.flush(s) {
				return
			}
		case ev, ok := <-s.Events():
			if !ok {
				return
			}
			l.relay(ev)
		}
	}
}

// flush sends the ears that changed. It reports false when the session is
// gone, so that the loop reconnects; any other refusal is reported and kept.
func (l *link) flush(s *client.Session) bool {
	for side := Left; side <= Right; side++ {
		l.mu.Lock()
		e, d := l.want[side], l.dirty[side]
		l.dirty[side] = false
		l.mu.Unlock()
		if !d {
			continue
		}
		ctx, cancel := context.WithTimeout(l.ctx, l.cfg.CallTimeout)
		err := s.SetEar(ctx, toClientSide(side), client.Ear{Icon: client.Icon{PNG: e.Icon.PNG, Symbol: e.Icon.Symbol}, Text: e.Text, Badge: e.Badge})
		cancel()
		if err == nil {
			continue
		}
		// A cancelled context (Close) lands here too: the error is kept and
		// reported, both dropped for a stopped link, and serve's next select
		// ends the session.
		if c := connect.CodeOf(err); c == connect.CodeNotFound || c == connect.CodeUnavailable {
			return false
		}
		// Kept wanted: the next flush (any later SetEar, or a new session) resends
		// it, unless the application has asked for something else meanwhile.
		l.mu.Lock()
		if earEqual(l.want[side], e) {
			l.dirty[side] = true
		}
		l.mu.Unlock()
		l.post(func() { l.onError(err) })
	}
	return true
}

func toClientSide(s Side) client.Side {
	if s == Right {
		return client.Right
	}
	return client.Left
}

// relay turns a daemon event into an Event, or drops it: nothing the daemon
// sends may panic the application or reach it malformed.
func (l *link) relay(ev client.Event) {
	var out Event
	switch ev.Kind {
	case client.MenuSelected:
		if len(ev.Path) == 0 || len(ev.Path) > 2 {
			return
		}
		for _, id := range ev.Path {
			if id == "" || len(id) > MaxIDBytes || !utf8.ValidString(id) {
				return
			}
		}
		out = Event{Kind: MenuSelected, Path: append([]string(nil), ev.Path...)}
	case client.Dismissed:
		out = Event{Kind: Dismissed}
	case client.Evicted:
		switch ev.Side {
		case client.Left:
			out = Event{Kind: Evicted, Side: Left}
		case client.Right:
			out = Event{Kind: Evicted, Side: Right}
		default:
			return
		}
	default:
		return
	}
	l.post(func() { l.onEvent(out) })
}
