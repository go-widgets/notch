package notch

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/go-macos/notchd/client"
	"github.com/go-macos/notchd/gen/notchd/v1"
	"github.com/go-widgets/mvvm"
)

func attach(t *testing.T) (*Model, *fakeDaemon) {
	t.Helper()
	f := newFake(t)
	m := testModel(t, f.path)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "attached", func() bool { return m.Status.Get() == Attached })
	return m, f
}

func (f *fakeDaemon) earCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.ears)
}

func TestNewValidates(t *testing.T) {
	if _, err := New(Config{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no app: %v", err)
	}
	if _, err := New(Config{App: "a", Icon: Symbol("a b")}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad icon: %v", err)
	}
	q := mvvm.NewQueue(nil)
	m, err := New(Config{App: "a", Queue: q})
	if err != nil || m.Queue() != q || m.Status.Get() != Stopped {
		t.Fatalf("New: %v", err)
	}
	c := (Config{RetryMin: time.Second}).withDefaults()
	if c.RetryMax != 10*time.Second || c.DialTimeout == 0 || c.CallTimeout == 0 {
		t.Errorf("defaults: %+v", c)
	}
	if c = (Config{RetryMin: time.Minute}).withDefaults(); c.RetryMax != time.Minute {
		t.Errorf("RetryMax below RetryMin: %+v", c)
	}
}

func TestEarsAreAppliedAndRegistrationCarriesTheApp(t *testing.T) {
	f := newFake(t)
	m := testModel(t, f.path)
	// Set before Start: wanted, and sent on attaching.
	if err := m.SetEar(Left, Ear{Icon: Symbol("bolt.fill"), Text: "82%"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(); !errors.Is(err, ErrStarted) {
		t.Errorf("second Start: %v", err)
	}
	if m.Status.Get() != Connecting {
		t.Errorf("status after Start = %v", m.Status.Get())
	}
	waitFor(t, m, "left ear", func() bool { return f.earCount() == 1 })
	f.mu.Lock()
	reg, ear := f.registered[0], f.ears[0]
	f.mu.Unlock()
	if reg.App != "test" || ear.Side != notchdv1.Side_SIDE_LEFT || ear.Text != "82%" || ear.Icon.GetSymbol() != "bolt.fill" {
		t.Errorf("registered %v, ear %v", reg, ear)
	}
	if err := m.SetEar(Right, Ear{Text: "R", Badge: "3"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "right ear", func() bool { return f.earCount() == 2 })
	f.mu.Lock()
	got := f.ears[1]
	f.mu.Unlock()
	if got.Side != notchdv1.Side_SIDE_RIGHT || got.Badge != "3" || m.Right.Get().Text != "R" {
		t.Errorf("right ear %v", got)
	}
	if err := m.ClearEar(Right); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "clear", func() bool { return f.earCount() == 3 })
	f.mu.Lock()
	cleared := f.ears[2]
	f.mu.Unlock()
	if cleared.Text != "" || cleared.Icon != nil || !m.Right.Get().IsZero() {
		t.Errorf("cleared %v", cleared)
	}
	if m.Reason.Get() != "" || m.LastError.Get() != nil {
		t.Errorf("reason %q err %v", m.Reason.Get(), m.LastError.Get())
	}
}

func TestSetEarRefusesBeforeChangingAnything(t *testing.T) {
	m, err := New(Config{App: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetEar(Side(5), Ear{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("side: %v", err)
	}
	if err := m.SetEar(Left, Ear{Badge: "123456789"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("badge: %v", err)
	}
	if !m.Left.Get().IsZero() {
		t.Error("a refused ear changed the observable")
	}
}

func TestUnavailableWhenNoDaemonThenAttachesWhenItStarts(t *testing.T) {
	f := newFake(t)
	f.stop()
	_ = f // path exists as a stale socket: connection refused
	m := testModel(t, f.path)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "unavailable", func() bool { return m.Status.Get() == Unavailable && m.Reason.Get() != "" })
	if err := m.Notify(Notification{Text: "x"}, nil); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Notify: %v", err)
	}
	if err := m.ShowMenu(rows(1, ""), 0, nil); !errors.Is(err, ErrUnavailable) {
		t.Errorf("ShowMenu: %v", err)
	}
	if err := m.SetEar(Left, Ear{Text: "kept"}); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	waitFor(t, m, "attached", func() bool { return m.Status.Get() == Attached })
	waitFor(t, m, "kept ear", func() bool { return f.earCount() == 1 })
}

// The kept ear is the first thing sent on attaching; a daemon that has already
// forgotten the session answers NotFound to it, which ends that attempt before
// the loop is entered, and the model registers again.
func TestSessionLostOnTheFirstFlushReconnects(t *testing.T) {
	f := newFake(t)
	f.stop()
	m := testModel(t, f.path)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "unavailable", func() bool { return m.Status.Get() == Unavailable })
	if err := m.SetEar(Left, Ear{Text: "kept"}); err != nil {
		t.Fatal(err)
	}
	f.with(func() { f.earErr = connect.NewError(connect.CodeNotFound, errors.New("no such session")) })
	f.start(t)
	waitFor(t, m, "registered twice", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.registered) >= 2
	})
	f.with(func() { f.earErr = nil })
	waitFor(t, m, "kept ear", func() bool { return f.earCount() >= 1 })
}

// A request cut short by Close is not a refusal: flush reports the session over
// and keeps nothing.
func TestFlushOfAStoppedLinkReportsTheSessionOver(t *testing.T) {
	f := newFake(t)
	c, err := client.Dial(f.path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Register(t.Context(), "t", client.Icon{})
	if err != nil {
		t.Fatal(err)
	}
	l := newLink(Config{}.withDefaults(), func(func()) {})
	l.want[Left], l.dirty[Left] = Ear{Text: "x"}, true
	l.cancel()
	if l.flush(s) {
		t.Error("flush on a stopped link reported a live session")
	}
	if l.dirty[Left] {
		t.Error("the ear was kept for a resend")
	}
}

func TestNoSocketAtAll(t *testing.T) {
	m := testModel(t, filepath.Join(t.TempDir(), "absent"))
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "unavailable", func() bool { return m.Status.Get() == Unavailable })
	if m.Reason.Get() == "" {
		t.Error("no reason")
	}
}

func TestDaemonRestartReattachesAndReappliesEars(t *testing.T) {
	m, f := attach(t)
	if err := m.SetEar(Left, Ear{Text: "keep"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "ear", func() bool { return f.earCount() == 1 })
	f.stop()
	waitFor(t, m, "unavailable", func() bool { return m.Status.Get() == Unavailable })
	if err := m.Notify(Notification{Text: "x"}, nil); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Notify while down: %v", err)
	}
	f.start(t)
	waitFor(t, m, "attached again", func() bool { return m.Status.Get() == Attached })
	waitFor(t, m, "ear again", func() bool { return f.earCount() == 2 })
	f.mu.Lock()
	again := f.ears[1]
	f.mu.Unlock()
	if again.Text != "keep" {
		t.Errorf("re-applied %v", again)
	}
}

func TestADaemonThatNeverAnswersIsGivenUpOn(t *testing.T) {
	f := newFake(t)
	f.with(func() { f.silent = true })
	m, err := New(Config{App: "a", Socket: f.path, DialTimeout: 80 * time.Millisecond, RetryMin: 10 * time.Millisecond, RetryMax: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "timeout", func() bool { return m.Status.Get() == Unavailable && m.Reason.Get() == "notchd did not answer in time" })
	// It is still retried: once the daemon answers, the model attaches, and the
	// session registered by the abandoned attempts is closed, not leaked.
	f.with(func() { f.silent = false })
	waitFor(t, m, "attached", func() bool { return m.Status.Get() == Attached })
	waitFor(t, m, "stray sessions closed", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.sessions) == 1
	})
}

func TestCloseDuringAConnectAttempt(t *testing.T) {
	f := newFake(t)
	f.with(func() { f.silent = true })
	m, err := New(Config{App: "a", Socket: f.path, DialTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "registered", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.registered) == 1
	})
	done := make(chan struct{})
	go func() { m.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close hangs on a daemon that never attaches")
	}
}

func TestEventsReachTheUIGoroutineAndMalformedOnesAreDropped(t *testing.T) {
	m, f := attach(t)
	var paths [][]string
	var dismissed int
	var evicted []Side
	m.OnMenu(func(p []string) { paths = append(paths, p) })
	m.OnDismissed(func() { dismissed++ })
	m.OnEvicted(func(s Side) { evicted = append(evicted, s) })
	// Malformed first, then a good one of each kind: if the bad ones were
	// delivered they would be in the slices ahead of the good.
	f.push(f.menuSelected())
	f.push(f.menuSelected("a", "b", "c"))
	f.push(f.menuSelected(""))
	// Not valid UTF-8 cannot cross the wire (protobuf refuses to marshal it),
	// so that case goes straight to the relay.
	m.lk.relay(client.Event{Kind: client.MenuSelected, Path: []string{"a\xff"}})
	m.lk.relay(client.Event{Kind: client.EventKind(99)})
	f.push(f.menuSelected(string(make([]byte, MaxIDBytes+1))))
	f.push(f.evicted(notchdv1.Side_SIDE_UNSPECIFIED))
	f.push(f.evicted(notchdv1.Side(9)))
	f.push(f.menuSelected("a", "a1"))
	f.push(&notchdv1.Event{Event: &notchdv1.Event_Dismissed{Dismissed: &notchdv1.Dismissed{}}})
	f.push(f.evicted(notchdv1.Side_SIDE_LEFT))
	f.push(f.evicted(notchdv1.Side_SIDE_RIGHT))
	waitFor(t, m, "events", func() bool { return len(evicted) == 2 })
	if len(paths) != 1 || len(paths[0]) != 2 || paths[0][0] != "a" || paths[0][1] != "a1" {
		t.Errorf("paths = %q", paths)
	}
	if dismissed != 1 || evicted[0] != Left || evicted[1] != Right {
		t.Errorf("dismissed %d evicted %v", dismissed, evicted)
	}
	if !m.Evicted.Get().Has(Left) || !m.Evicted.Get().Has(Right) {
		t.Error("Evicted not set")
	}
	// Asking for the ear again clears its mark.
	if err := m.SetEar(Left, Ear{Text: "again"}); err != nil {
		t.Fatal(err)
	}
	if m.Evicted.Get().Has(Left) || !m.Evicted.Get().Has(Right) {
		t.Errorf("Evicted = %v", m.Evicted.Get())
	}
}

func TestEventsWithoutHandlersAreHarmless(t *testing.T) {
	m, f := attach(t)
	f.push(f.menuSelected("a"))
	f.push(&notchdv1.Event{Event: &notchdv1.Event_Dismissed{Dismissed: &notchdv1.Dismissed{}}})
	f.push(f.evicted(notchdv1.Side_SIDE_LEFT))
	waitFor(t, m, "evicted", func() bool { return m.Evicted.Get().Has(Left) })
}

func TestNotifyAndShowMenu(t *testing.T) {
	m, f := attach(t)
	f.with(func() { f.position = 2 })
	prog := 0.25
	type result struct {
		pos int
		err error
	}
	var got []result
	record := func(pos int, err error) { got = append(got, result{pos, err}) }
	if err := m.Notify(Notification{Text: "Build finished", Subtitle: "ok", Duration: 3 * time.Second, Progress: &prog}, record); err != nil {
		t.Fatal(err)
	}
	menu := []MenuItem{{ID: "a", Label: "Pause", Icon: Symbol("pause"), Submenu: []MenuItem{{ID: "a1", Label: "Later", Disabled: true}}}, {ID: "b", Label: "Quit"}}
	if err := m.ShowMenu(menu, time.Minute, record); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "both done", func() bool { return len(got) == 2 })
	for _, r := range got {
		if r.err != nil || r.pos != 2 {
			t.Errorf("result %+v", r)
		}
	}
	f.mu.Lock()
	n, mn := f.notifies[0], f.menus[0]
	f.mu.Unlock()
	if n.Text != "Build finished" || n.Subtitle != "ok" || n.DurationMs != 3000 || n.Progress.GetFraction() != 0.25 {
		t.Errorf("notify %v", n)
	}
	if mn.TimeoutSeconds != 60 || len(mn.Items) != 2 || mn.Items[0].Submenu[0].Id != "a1" || !mn.Items[0].Submenu[0].Disabled || mn.Items[0].Icon.GetSymbol() != "pause" {
		t.Errorf("menu %v", mn)
	}
	// A nil done is allowed.
	if err := m.Notify(Notification{Text: "quiet"}, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "quiet notify", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.notifies) == 2
	})
}

func TestNotifyAndShowMenuRefuseLocally(t *testing.T) {
	m, f := attach(t)
	for name, err := range map[string]error{
		"notify":   m.Notify(Notification{}, nil),
		"menu":     m.ShowMenu(nil, 0, nil),
		"timeout":  m.ShowMenu(rows(1, ""), time.Hour, nil),
		"too long": m.Notify(Notification{Text: "t", Duration: time.Hour}, nil),
	} {
		wantInvalid(t, name, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.notifies)+len(f.menus) != 0 {
		t.Error("a refused call reached the daemon")
	}
}

func TestDaemonRefusalIsReported(t *testing.T) {
	m, f := attach(t)
	f.with(func() { f.rpcErr = connect.NewError(connect.CodeResourceExhausted, errors.New("rate limit")) })
	var nerr, merr error
	var nd, md bool
	if err := m.Notify(Notification{Text: "x"}, func(_ int, err error) { nerr, nd = err, true }); err != nil {
		t.Fatal(err)
	}
	if err := m.ShowMenu(rows(1, ""), 0, func(_ int, err error) { merr, md = err, true }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "refusals", func() bool { return nd && md })
	if connect.CodeOf(nerr) != connect.CodeResourceExhausted || connect.CodeOf(merr) != connect.CodeResourceExhausted {
		t.Errorf("errors: %v, %v", nerr, merr)
	}
}

func TestEarRefusalIsKeptAsLastErrorAndLostSessionReconnects(t *testing.T) {
	m, f := attach(t)
	f.with(func() { f.earErr = connect.NewError(connect.CodeResourceExhausted, errors.New("rate limit")) })
	if err := m.SetEar(Left, Ear{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "LastError", func() bool { return m.LastError.Get() != nil })
	if connect.CodeOf(m.LastError.Get()) != connect.CodeResourceExhausted || m.Status.Get() != Attached {
		t.Errorf("err %v status %v", m.LastError.Get(), m.Status.Get())
	}
	// The daemon forgot the session (it expired): SetEar answers NotFound, and
	// the model registers again and re-applies the ear.
	f.with(func() {
		f.earErr = connect.NewError(connect.CodeNotFound, errors.New("no such session"))
	})
	if err := m.SetEar(Left, Ear{Text: "y"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "registered twice", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.registered) >= 2
	})
	f.with(func() { f.earErr = nil })
	waitFor(t, m, "ear re-applied", func() bool { return f.earCount() >= 1 && m.LastError.Get() == nil })
}

func TestCloseRemovesTheSession(t *testing.T) {
	m, f := attach(t)
	m.Close()
	m.Close() // twice
	if m.Status.Get() != Stopped {
		t.Errorf("status %v", m.Status.Get())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unregisters != 1 || len(f.sessions) != 0 {
		t.Errorf("unregisters %d sessions %d", f.unregisters, len(f.sessions))
	}
}

func TestCloseWhileWaitingToReconnect(t *testing.T) {
	f := newFake(t)
	m, err := New(Config{App: "a", Socket: f.path, DialTimeout: time.Second, RetryMin: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "attached", func() bool { return m.Status.Get() == Attached })
	f.stop()
	waitFor(t, m, "lost", func() bool { return m.Status.Get() == Unavailable })
	m.Close() // the link is asleep for an hour: Close wakes it
	if m.Status.Get() != Stopped {
		t.Errorf("status %v", m.Status.Get())
	}
}

func TestCloseDoesNotWaitForAWedgedDaemon(t *testing.T) {
	f := newFake(t)
	m, err := New(Config{App: "a", Socket: f.path, DialTimeout: time.Second, CallTimeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "attached", func() bool { return m.Status.Get() == Attached })
	f.with(func() { f.hang = true })
	start := time.Now()
	m.Close()
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Close took %v", d)
	}
}

func TestOperationsBeforeStartAreUnavailable(t *testing.T) {
	m, err := New(Config{App: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Notify(Notification{Text: "x"}, nil); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Notify: %v", err)
	}
}

func TestNothingQueuedByAStoppedLinkRuns(t *testing.T) {
	f := newFake(t)
	m, err := New(Config{App: "a", Socket: f.path, DialTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	f.with(func() { f.silent = true })
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "registered", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.registered) == 1
	})
	m.Close()
	m.Queue().Drain() // what the closing link left queued
	if m.Status.Get() != Stopped {
		t.Errorf("status %v after Close and a drain", m.Status.Get())
	}
}

func TestARefusedEarIsResentWithTheNextChange(t *testing.T) {
	m, f := attach(t)
	f.with(func() { f.earErr = connect.NewError(connect.CodeResourceExhausted, errors.New("rate limit")) })
	if err := m.SetEar(Left, Ear{Text: "L"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "refusal", func() bool { return m.LastError.Get() != nil })
	f.with(func() { f.earErr = nil })
	if err := m.SetEar(Right, Ear{Text: "R"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "both ears", func() bool { return f.earCount() == 2 })
}

func TestSubResolutionDurationsAreRefused(t *testing.T) {
	wantInvalid(t, "duration", Notification{Text: "t", Duration: time.Microsecond}.Validate())
	wantInvalid(t, "timeout", validateMenuTimeout(time.Millisecond))
}

func TestCloseWithoutStart(t *testing.T) {
	m, err := New(Config{App: "a"})
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
	if m.Status.Get() != Stopped {
		t.Error("status")
	}
}

func TestNoNotchPlatformDoesNotDial(t *testing.T) {
	old := hasNotch
	t.Cleanup(func() { hasNotch = old })
	hasNotch = false
	m, err := New(Config{App: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	if m.Status.Get() != Unavailable || m.Reason.Get() == "" {
		t.Errorf("status %v reason %q", m.Status.Get(), m.Reason.Get())
	}
	if err := m.Notify(Notification{Text: "x"}, nil); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Notify: %v", err)
	}
	if err := m.SetEar(Left, Ear{Text: "still recorded"}); err != nil || m.Left.Get().Text != "still recorded" {
		t.Errorf("SetEar: %v", err)
	}
}

func TestDialFailureIsUnavailable(t *testing.T) {
	old := dial
	t.Cleanup(func() { dial = old })
	dial = func(string) (*client.Client, error) { return nil, errors.New("no HOME") }
	m, err := New(Config{App: "a", Socket: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	if m.Status.Get() != Unavailable || m.Reason.Get() != "no HOME" {
		t.Errorf("status %v reason %q", m.Status.Get(), m.Reason.Get())
	}
}
