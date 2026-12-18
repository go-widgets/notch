package notch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/go-macos/notchd/gen/notchd/v1"
	"github.com/go-macos/notchd/gen/notchd/v1/notchdv1connect"
)

// fakeDaemon serves notchd's real wire contract (the generated handler) on a
// Unix socket. It records what it is sent and can be told to misbehave.
type fakeDaemon struct {
	notchdv1connect.UnimplementedNotchdHandler

	path string
	srv  *http.Server

	mu          sync.Mutex
	next        int
	sessions    map[string]chan *notchdv1.Event
	ears        []*notchdv1.SetEarRequest
	notifies    []*notchdv1.NotifyRequest
	menus       []*notchdv1.ShowMenuRequest
	registered  []*notchdv1.RegisterRequest
	unregisters int
	silent      bool  // Events never sends "attached"
	earErr      error // SetEar answers this
	rpcErr      error // Notify and ShowMenu answer this
	position    uint32
	hang        bool // Unregister never answers
}

func newFake(t *testing.T) *fakeDaemon {
	t.Helper()
	dir, err := os.MkdirTemp("", "nt") // short: a Unix socket path is limited to ~104 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeDaemon{path: filepath.Join(dir, "s"), sessions: map[string]chan *notchdv1.Event{}}
	f.start(t)
	t.Cleanup(f.stop)
	return f
}

func (f *fakeDaemon) start(t *testing.T) {
	t.Helper()
	_ = os.Remove(f.path)
	ln, err := net.Listen("unix", f.path)
	if err != nil {
		t.Fatal(err)
	}
	_, h := notchdv1connect.NewNotchdHandler(f)
	srv := &http.Server{Handler: h, Protocols: new(http.Protocols)}
	srv.Protocols.SetUnencryptedHTTP2(true)
	f.mu.Lock()
	f.srv = srv
	f.mu.Unlock()
	go srv.Serve(ln)
}

func (f *fakeDaemon) stop() {
	f.mu.Lock()
	srv := f.srv
	f.sessions = map[string]chan *notchdv1.Event{}
	f.mu.Unlock()
	if srv != nil {
		srv.Close()
	}
}

func (f *fakeDaemon) Register(_ context.Context, r *connect.Request[notchdv1.RegisterRequest]) (*connect.Response[notchdv1.RegisterResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	id := fmt.Sprintf("session-%d", f.next)
	f.sessions[id] = make(chan *notchdv1.Event, 16)
	f.registered = append(f.registered, r.Msg)
	return connect.NewResponse(&notchdv1.RegisterResponse{SessionId: id}), nil
}

func (f *fakeDaemon) Unregister(ctx context.Context, r *connect.Request[notchdv1.UnregisterRequest]) (*connect.Response[notchdv1.Empty], error) {
	f.mu.Lock()
	hang := f.hang
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unregisters++
	if _, ok := f.sessions[r.Msg.SessionId]; !ok {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such session"))
	}
	delete(f.sessions, r.Msg.SessionId)
	return connect.NewResponse(&notchdv1.Empty{}), nil
}

func (f *fakeDaemon) SetEar(_ context.Context, r *connect.Request[notchdv1.SetEarRequest]) (*connect.Response[notchdv1.Empty], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.earErr != nil {
		return nil, f.earErr
	}
	f.ears = append(f.ears, r.Msg)
	return connect.NewResponse(&notchdv1.Empty{}), nil
}

func (f *fakeDaemon) ShowMenu(_ context.Context, r *connect.Request[notchdv1.ShowMenuRequest]) (*connect.Response[notchdv1.ShowMenuResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rpcErr != nil {
		return nil, f.rpcErr
	}
	f.menus = append(f.menus, r.Msg)
	return connect.NewResponse(&notchdv1.ShowMenuResponse{Position: f.position}), nil
}

func (f *fakeDaemon) Notify(_ context.Context, r *connect.Request[notchdv1.NotifyRequest]) (*connect.Response[notchdv1.NotifyResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rpcErr != nil {
		return nil, f.rpcErr
	}
	f.notifies = append(f.notifies, r.Msg)
	return connect.NewResponse(&notchdv1.NotifyResponse{Position: f.position}), nil
}

func (f *fakeDaemon) Events(ctx context.Context, r *connect.Request[notchdv1.EventsRequest], st *connect.ServerStream[notchdv1.Event]) error {
	f.mu.Lock()
	ch, ok := f.sessions[r.Msg.SessionId]
	silent := f.silent
	f.mu.Unlock()
	if !ok {
		return connect.NewError(connect.CodeNotFound, errors.New("no such session"))
	}
	// A silent daemon attaches late, once told to: the session of an attempt
	// the model gave up on then comes back and must be closed.
	for silent {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(10 * time.Millisecond):
		}
		f.mu.Lock()
		silent = f.silent
		f.mu.Unlock()
	}
	{
		if err := st.Send(&notchdv1.Event{Event: &notchdv1.Event_Attached{Attached: &notchdv1.Attached{}}}); err != nil {
			return err
		}
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev := <-ch:
			if err := st.Send(ev); err != nil {
				return err
			}
		}
	}
}

// push sends an event to every live session.
func (f *fakeDaemon) push(ev *notchdv1.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ch := range f.sessions {
		ch <- ev
	}
}

func (f *fakeDaemon) menuSelected(path ...string) *notchdv1.Event {
	return &notchdv1.Event{Event: &notchdv1.Event_MenuSelected{MenuSelected: &notchdv1.MenuSelected{Path: path}}}
}

func (f *fakeDaemon) evicted(side notchdv1.Side) *notchdv1.Event {
	return &notchdv1.Event{Event: &notchdv1.Event_Evicted{Evicted: &notchdv1.Evicted{Side: side}}}
}

func (f *fakeDaemon) with(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

// testModel returns a started model against f, with fast retries.
func testModel(t *testing.T, socket string) *Model {
	t.Helper()
	m, err := New(Config{App: "test", Socket: socket, DialTimeout: 300 * time.Millisecond, CallTimeout: 2 * time.Second, RetryMin: 10 * time.Millisecond, RetryMax: 40 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

// waitFor drains the model's queue, as a host does each frame, until cond holds.
func waitFor(t *testing.T, m *Model, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		m.Queue().Drain()
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s (status %v, reason %q)", what, m.Status.Get(), m.Reason.Get())
		}
		time.Sleep(2 * time.Millisecond)
	}
}
