// Package notch lets a go-widgets application use the MacBook notch.
//
// The notch is not a drawing surface here. It is shared by every application
// that wants it, so a single daemon, notchd (github.com/go-macos/notchd), owns
// it, and this package is an application's side of that arrangement: a
// view-model (go-widgets/mvvm) the application binds to.
//
//   - Ears: [Model.Left] and [Model.Right] are Observables of what each ear
//     shows. [Model.SetEar] changes one; the daemon is told asynchronously.
//   - [Model.Status] and [Model.Reason] say whether the notch is there at all:
//     [Attached], or [Unavailable] and why (not macOS, notchd not running, the
//     daemon restarted). The model reconnects by itself and re-applies the ears.
//   - [Model.Notify] and [Model.ShowMenu] queue a notification or a menu; what
//     the user does with them comes back through [Model.OnMenu],
//     [Model.OnDismissed] and [Model.OnEvicted].
//
// Like every mvvm view-model, a Model belongs to the UI goroutine: its methods
// and Observables are used there. What happens on other goroutines (the
// connection, the daemon's events) is posted to the [mvvm.Queue] the host
// drains each frame, so the application never sees a callback off its UI thread.
//
// Where there is no notch the model says so ([Unavailable]) and every call
// answers [ErrUnavailable]; it never blocks and never panics.
package notch

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/go-macos/notchd/client"
	"github.com/go-widgets/mvvm"
)

// Status is the state of the link to the notch.
type Status int

// The states.
const (
	// Stopped: [Model.Start] has not run, or [Model.Close] has.
	Stopped Status = iota
	// Connecting: looking for the daemon.
	Connecting
	// Attached: the session is registered; ears, notifications and menus work.
	Attached
	// Unavailable: no notch to use right now; [Model.Reason] says why. The model
	// keeps trying unless the platform has no notch at all.
	Unavailable
)

func (s Status) String() string {
	switch s {
	case Stopped:
		return "stopped"
	case Connecting:
		return "connecting"
	case Attached:
		return "attached"
	case Unavailable:
		return "unavailable"
	}
	return "Status(?)"
}

var (
	// ErrUnavailable is returned when the notch cannot be used: not macOS, notchd
	// not running or not attached yet.
	ErrUnavailable = errors.New("notch: not available")
	// ErrStarted is returned by a second [Model.Start].
	ErrStarted = errors.New("notch: already started")
)

// EventKind says which fields of an [Event] are meaningful.
type EventKind int

// The kinds of event.
const (
	// MenuSelected: Path holds the ids of the chosen row (one, or two for a row
	// of a submenu).
	MenuSelected EventKind = iota + 1
	// Dismissed: a panel of this application left without a selection.
	Dismissed
	// Evicted: the ear on Side lost its slot to a higher priority application.
	Evicted
)

// Event is something that happened in the notch.
type Event struct {
	Kind EventKind
	Path []string
	Side Side
}

// SideSet is a set of ears.
type SideSet uint8

// Has reports whether s is in the set.
func (ss SideSet) Has(s Side) bool { return s.valid() && ss&(1<<uint(s)) != 0 }

func (ss SideSet) with(s Side) SideSet    { return ss | 1<<uint(s) }
func (ss SideSet) without(s Side) SideSet { return ss &^ (1 << uint(s)) }

// dial is a variable so that a test can make it fail: client.Dial only errors
// when the default socket path cannot be worked out.
var dial = client.Dial

// hasNotch is platformHasNotch, a variable so a test can play the other OS.
var hasNotch = platformHasNotch

// Config describes the application to the notch.
type Config struct {
	// App is the name the notch knows this application by (required, at most 64
	// characters). Ear priorities in notchd are per name.
	App string
	// Icon is the application's own icon (optional).
	Icon Icon
	// Socket is notchd's socket. "" is the default, and on a platform without a
	// notch the model then reports [Unavailable] without dialing at all; a
	// socket named here is always tried (it is how the tests, and a notchd
	// somewhere unusual, are reached).
	Socket string
	// Queue carries what happens off the UI goroutine back to it. nil makes one
	// without a wake function, reachable as [Model.Queue]: the host drains it.
	Queue *mvvm.Queue
	// DialTimeout bounds finding and registering with the daemon (default 3 s).
	DialTimeout time.Duration
	// CallTimeout bounds each request to it (default 5 s).
	CallTimeout time.Duration
	// RetryMin and RetryMax bound the wait between attempts to reach the daemon,
	// which doubles from the first to the second (default 500 ms, 10 s).
	RetryMin, RetryMax time.Duration
}

func (c Config) withDefaults() Config {
	if c.DialTimeout <= 0 {
		c.DialTimeout = 3 * time.Second
	}
	if c.CallTimeout <= 0 {
		c.CallTimeout = 5 * time.Second
	}
	if c.RetryMin <= 0 {
		c.RetryMin = 500 * time.Millisecond
	}
	if c.RetryMax < c.RetryMin {
		c.RetryMax = max(10*time.Second, c.RetryMin)
	}
	return c
}

// Model is the view-model of the notch. See the package comment.
type Model struct {
	// Status and Reason mirror the link to the notch. Reason is "" unless the
	// status is Unavailable.
	Status *mvvm.Observable[Status]
	Reason *mvvm.Observable[string]
	// Left and Right are what each ear should show. Evicted holds the ears whose
	// slot was taken by a higher priority application; setting an ear again
	// clears its mark and asks once more.
	Left, Right *mvvm.Observable[Ear]
	Evicted     *mvvm.Observable[SideSet]
	// LastError is the latest refusal or failure of a request the daemon
	// accepted the session for (a rate limit, say). nil when none.
	LastError *mvvm.Observable[error]

	cfg   Config
	queue *mvvm.Queue

	onMenu      func(path []string)
	onDismissed func()
	onEvicted   func(Side)

	mu      sync.Mutex
	started bool
	lk      *link
}

// New returns a model that has not started: nothing is dialed until
// [Model.Start]. The configuration is validated here.
func New(cfg Config) (*Model, error) {
	if err := validateApp(cfg.App); err != nil {
		return nil, err
	}
	if err := cfg.Icon.Validate(); err != nil {
		return nil, err
	}
	cfg = cfg.withDefaults()
	q := cfg.Queue
	if q == nil {
		q = mvvm.NewQueue(nil)
	}
	return &Model{
		Status:    mvvm.NewObservable(Stopped),
		Reason:    mvvm.NewObservable(""),
		Left:      mvvm.NewObservableEq(Ear{}, earEqual),
		Right:     mvvm.NewObservableEq(Ear{}, earEqual),
		Evicted:   mvvm.NewObservable(SideSet(0)),
		LastError: mvvm.NewObservableEq[error](nil, func(a, b error) bool { return a == b }),
		cfg:       cfg,
		queue:     q,
	}, nil
}

// Queue is the queue the model posts to; the host drains it on the UI goroutine.
func (m *Model) Queue() *mvvm.Queue { return m.queue }

// OnMenu sets the function run (on the UI goroutine) when the user picks a row
// of a menu this application showed. path is the row's id, preceded by its
// parent's for a submenu row.
func (m *Model) OnMenu(fn func(path []string)) { m.onMenu = fn }

// OnDismissed sets the function run when a menu or notification of this
// application left without a selection.
func (m *Model) OnDismissed(fn func()) { m.onDismissed = fn }

// OnEvicted sets the function run when an ear was taken by a higher priority
// application. [Model.Evicted] holds the same fact as state.
func (m *Model) OnEvicted(fn func(Side)) { m.onEvicted = fn }

// Start begins looking for the notch, in the background; it returns at once.
// Watch [Model.Status].
func (m *Model) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started {
		return ErrStarted
	}
	m.started = true
	if m.cfg.Socket == "" && !hasNotch {
		m.Status.Set(Unavailable)
		m.Reason.Set("the notch needs macOS and notchd")
		return nil
	}
	c, err := dial(m.cfg.Socket)
	if err != nil {
		m.Status.Set(Unavailable)
		m.Reason.Set(err.Error())
		return nil
	}
	l := newLink(m.cfg, m.queue.Post)
	// Ears set before Start are what the application already wants shown.
	for side, e := range [2]Ear{m.Left.Get(), m.Right.Get()} {
		l.want[side], l.dirty[side] = e, !e.IsZero()
	}
	l.onStatus, l.onEvent, l.onError = m.applyStatus, m.applyEvent, func(err error) { m.LastError.Set(err) }
	m.lk = l
	m.Status.Set(Connecting)
	go func() {
		l.run(c)
		c.Close()
	}()
	return nil
}

// Close removes everything this application showed and stops. Safe to call
// twice, and without Start. A Model is single use: it cannot be started again.
// Events and status changes of the stopped link are dropped; the done callbacks
// of requests already sent still run, with whatever answer they got.
func (m *Model) Close() {
	m.mu.Lock()
	l := m.lk
	m.lk = nil
	m.mu.Unlock()
	if l != nil {
		l.cancel()
		<-l.done
	}
	m.Status.Set(Stopped)
	m.Reason.Set("")
}

func (m *Model) applyStatus(s Status, reason string) {
	m.Reason.Set(reason)
	m.Status.Set(s)
	if s == Attached {
		m.LastError.Set(nil)
	}
}

func (m *Model) applyEvent(ev Event) {
	switch ev.Kind {
	case MenuSelected:
		if m.onMenu != nil {
			m.onMenu(ev.Path)
		}
	case Dismissed:
		if m.onDismissed != nil {
			m.onDismissed()
		}
	case Evicted:
		m.Evicted.Set(m.Evicted.Get().with(ev.Side))
		if m.onEvicted != nil {
			m.onEvicted(ev.Side)
		}
	}
}

// SetEar sets one ear. A zero Ear clears it. The ear is validated here; the
// observable changes at once and the daemon is told in the background, so this
// works (and is kept, to be applied on attaching) while the notch is
// unavailable.
func (m *Model) SetEar(side Side, e Ear) error {
	if !side.valid() {
		return invalid("no such ear %d", int(side))
	}
	if err := e.Validate(); err != nil {
		return err
	}
	if side == Left {
		m.Left.Set(e)
	} else {
		m.Right.Set(e)
	}
	m.Evicted.Set(m.Evicted.Get().without(side))
	m.mu.Lock()
	l := m.lk
	m.mu.Unlock()
	if l != nil {
		l.setEar(side, e)
	}
	return nil
}

// ClearEar empties one ear.
func (m *Model) ClearEar(side Side) error { return m.SetEar(side, Ear{}) }

func (m *Model) attached() (*client.Session, error) {
	m.mu.Lock()
	l := m.lk
	m.mu.Unlock()
	if l == nil {
		return nil, ErrUnavailable
	}
	if s := l.session(); s != nil {
		return s, nil
	}
	return nil, ErrUnavailable
}

// Notify queues a notification. done, if not nil, runs on the UI goroutine with
// the notification's place in the daemon's queue (0 = on screen) or the daemon's
// refusal. The error returned here is a refusal before anything was sent: a
// value outside the limits, or [ErrUnavailable].
func (m *Model) Notify(n Notification, done func(position int, err error)) error {
	if err := n.Validate(); err != nil {
		return err
	}
	s, err := m.attached()
	if err != nil {
		return err
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), m.cfg.CallTimeout)
		defer cancel()
		pos, err := s.Notify(ctx, client.Notification{Text: n.Text, Subtitle: n.Subtitle, Duration: n.Duration, Progress: n.Progress})
		m.finish(done, pos, err)
	}()
	return nil
}

// ShowMenu queues a menu that stays up for timeout (0 = the daemon's default,
// 30 s). The choice arrives through [Model.OnMenu]; done is as for Notify.
func (m *Model) ShowMenu(items []MenuItem, timeout time.Duration, done func(position int, err error)) error {
	if err := ValidateMenu(items); err != nil {
		return err
	}
	if err := validateMenuTimeout(timeout); err != nil {
		return err
	}
	s, err := m.attached()
	if err != nil {
		return err
	}
	ci := toClientItems(items)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), m.cfg.CallTimeout)
		defer cancel()
		pos, err := s.ShowMenu(ctx, ci, timeout)
		m.finish(done, pos, err)
	}()
	return nil
}

func (m *Model) finish(done func(int, error), pos int, err error) {
	if done != nil {
		m.queue.Post(func() { done(pos, err) })
	}
}

func toClientItems(in []MenuItem) []client.MenuItem {
	out := make([]client.MenuItem, 0, len(in))
	for _, it := range in {
		out = append(out, client.MenuItem{
			ID: it.ID, Label: it.Label, Icon: client.Icon{PNG: it.Icon.PNG, Symbol: it.Icon.Symbol},
			Submenu: toClientItems(it.Submenu), Disabled: it.Disabled,
		})
	}
	return out
}
