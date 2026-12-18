//go:build live && darwin

package notch

import (
	"context"
	"os/exec"
	"testing"
	"time"
)

// notchdCLI is the installed app's own binary; `ctl ping` registers and closes
// a session, so it answers whether the daemon is up on the default socket.
const notchdCLI = "/Applications/Notchd.app/Contents/MacOS/Notchd"

// TestLiveEarAndNotificationAgainstTheInstalledDaemon drives the real daemon
// through the model. Nothing is captured from the screen: the evidence is what
// the daemon ANSWERED -- an attached session, a SetEar it accepted (a refused
// one would land in LastError), and a Notify whose queue position it returned.
// It skips when notchd is not running, so it never fails a machine without it.
func TestLiveEarAndNotificationAgainstTheInstalledDaemon(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, notchdCLI, "ctl", "ping").Run(); err != nil {
		t.Skipf("notchd is not answering (%v): nothing to drive", err)
	}
	m, err := New(Config{App: "go-widgets/notch live test"})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.SetEar(Left, Ear{Icon: Symbol("checkmark.circle"), Text: "live"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "attached to the real daemon", func() bool { return m.Status.Get() == Attached })

	var pos int
	var nerr error
	var done bool
	if err := m.Notify(Notification{Text: "go-widgets/notch live test", Duration: 2 * time.Second}, func(p int, err error) { pos, nerr, done = p, err, true }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "the daemon's answer to Notify", func() bool { return done })
	if nerr != nil {
		t.Fatalf("Notify refused: %v", nerr)
	}
	// The ear was sent before the notification on the same session: had the
	// daemon refused it, LastError would hold why.
	if e := m.LastError.Get(); e != nil {
		t.Fatalf("SetEar refused: %v", e)
	}
	t.Logf("attached; ear set; notification accepted at queue position %d", pos)

	m.Close()
	if m.Status.Get() != Stopped {
		t.Errorf("status after Close = %v", m.Status.Get())
	}
}
