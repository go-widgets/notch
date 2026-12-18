// Command notchdemo shows a left ear and a notification through notchd, and
// prints what comes back. It stands in for an application's UI loop: a real
// go-widgets app passes its wake function to the queue and drains it on its UI
// goroutine each frame, exactly as the loop below does.
package main

import (
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/go-widgets/mvvm"
	"github.com/go-widgets/notch"
)

func main() {
	wake := make(chan struct{}, 1)
	q := mvvm.NewQueue(func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	m, err := notch.New(notch.Config{App: "notchdemo", Queue: q})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer m.Close()

	m.Status.Subscribe(func(s notch.Status) { fmt.Println("status:", s, m.Reason.Get()) })
	m.OnMenu(func(path []string) { fmt.Println("menu:", path) })
	m.OnDismissed(func() { fmt.Println("dismissed") })
	m.OnEvicted(func(s notch.Side) { fmt.Println("evicted:", s) })

	if err := m.SetEar(notch.Left, notch.Ear{Icon: notch.Symbol("bolt.fill"), Text: "demo"}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := m.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	err = m.Notify(notch.Notification{Text: "Hello from go-widgets", Duration: 3 * time.Second}, func(pos int, err error) {
		fmt.Println("notification: position", pos, "error", err)
	})
	if err != nil { // notch.ErrUnavailable: no notchd; the ear is kept for when it appears
		fmt.Println("notification not sent:", err)
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	for {
		select {
		case <-wake:
			q.Drain() // the UI goroutine
		case <-stop:
			return
		}
	}
}
