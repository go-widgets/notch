# go-widgets/notch

Use the MacBook notch from a go-widgets application, as a **client of the
[notchd](https://github.com/go-macos/notchd) daemon**. Several applications share
the notch through the daemon; this module is the go-widgets side: a view-model
(`*Model`) the application binds to.

The notch is not a drawing surface here. notchd exposes **ears** (an icon and a
short text on the left or right of the notch), **notifications**, **menus** and
**events**. The model maps them to go-widgets concepts:

| notchd | go-widgets |
|---|---|
| connection / session | `Model.Status`, `Model.Reason` (`mvvm.Observable`) |
| ear | `Model.SetEar(side, Ear)`, `ClearEar`; observables `Left`, `Right` |
| ear lost its slot | `Model.Evicted` observable and `OnEvicted` callback |
| notification | `Model.Notify(Notification, done)` |
| menu | `Model.ShowMenu(items, timeout, done)`, `OnMenu(path)`, `OnDismissed()` |

```go
q := mvvm.NewQueue(wake)          // wake: ask the UI loop for a frame
m, _ := notch.New(notch.Config{App: "My app", Queue: q})
m.OnMenu(func(path []string) { /* runs on the UI goroutine */ })
_ = m.SetEar(notch.Left, notch.Ear{Icon: notch.Symbol("bolt.fill"), Text: "82%"})
_ = m.Start()
defer m.Close()
// each frame, on the UI goroutine:
q.Drain()
```

Observables are not goroutine-safe, so the network work happens on a supervisor
goroutine and every result reaches the UI goroutine through the `mvvm.Queue`.
A runnable console version is `examples/notchdemo`.

## When the notch is not there

Never a crash, never a hang:

- not macOS (and no explicit `Config.Socket`): `Status` is `Unavailable` with a
  reason, and nothing is dialled;
- notchd not running: `Unavailable`; `Notify` and `ShowMenu` return
  `ErrUnavailable`; ears you set are remembered and applied when it appears;
- connecting is bounded by `DialTimeout` (default 3 s) and every call by
  `CallTimeout` (5 s), including the attach wait inside notchd's `Register`,
  which has no deadline of its own;
  (notchd's client cannot cancel an attach that never completes, nor a
  `Session.Close` in flight: against a daemon that accepts and never answers,
  one idle stream and goroutine pair stays behind per attempt, until the
  daemon closes it. Tracked upstream in go-macos/notchd.)
- the daemon restarts or the connection drops: the model reconnects with backoff
  (500 ms doubling to 10 s) and re-applies the ears;
- eviction by a higher-priority app is surfaced (`Evicted`, `OnEvicted`); asking
  for the ear again clears the mark;
- malformed events from the daemon (bad path length, empty or oversized ids,
  unknown side or kind) are dropped, never panic.

## Limits, checked client-side

Matching notchd's table, so a bad request is refused with `ErrInvalid` before it
is sent: app 64 runes; text, subtitle, label 200 runes; badge 8 runes; item id
and SF Symbol name 64 bytes (`[A-Za-z0-9._-]`); PNG at most 64 KiB and
128x128 (header read only, never decoded); menu icons 256 KiB per request; menu
12 rows per level, 64 items, 2 levels, unique ids; notification at most 60 s;
menu timeout at most 120 s; progress in [0, 1].

## Why a new module

`go-widgets/tray` is a per-OS backend (purego, D-Bus, Win32) and stays small. The
notch is a shared-daemon client that pulls in connect-go and protobuf, so it
lives in its own module rather than bloating every tray user.

## Testing

A fake notchd serves the real generated handlers on a temporary Unix socket; the
portable code is held at 100% coverage in CI, with `-race`, a fuzzed validator
and govulncheck. On a Mac with Notchd.app installed,
`go test -tags live -run Live -v` drives the real daemon: it asserts an attached
session, an accepted ear and a notification answered with its queue position
(evidence read back from the daemon, no screen capture). It skips when notchd is
not running.

Requires Go 1.27.5 (notchd's own requirement). BSD-3-Clause.
