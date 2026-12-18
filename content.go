package notch

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"time"
	"unicode"
	"unicode/utf8"
)

// The notch is shared: notchd, the daemon this package talks to, refuses what
// is outside its limits. They are checked here too, before anything is sent, so
// a caller learns of a mistake at the call (a typed error, synchronously) and
// not from a remote refusal that arrives after the fact. The numbers are
// notchd v0.2.0's table (README, "Limits").
const (
	MaxAppRunes     = 64  // an application name
	MaxTextRunes    = 200 // a text, a subtitle, a menu label
	MaxBadgeRunes   = 8
	MaxIDBytes      = 64 // a menu item id
	MaxSymbolBytes  = 64 // an SF Symbol name
	MaxIconBytes    = 64 << 10
	MaxIconPixels   = 128 // width and height, each
	MaxRequestIcons = 256 << 10
	MaxRowsPerLevel = 12
	MaxMenuItems    = 64 // all levels together
	MaxNotification = 60 * time.Second
	MaxMenuTimeout  = 120 * time.Second
)

// ErrInvalid wraps every client-side refusal; test with errors.Is.
var ErrInvalid = errors.New("notch: invalid argument")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Icon is a PNG (at most 64 KiB and 128 x 128 pixels) or an SF Symbol name, or
// neither.
type Icon struct {
	PNG    []byte
	Symbol string
}

// Symbol returns an SF Symbol icon.
func Symbol(name string) Icon { return Icon{Symbol: name} }

// IsZero reports an icon that is neither a PNG nor a symbol.
func (i Icon) IsZero() bool { return len(i.PNG) == 0 && i.Symbol == "" }

// Validate checks the icon without decoding its pixels: the length is capped
// first, then only the PNG header is read.
func (i Icon) Validate() error {
	_, err := i.validate()
	return err
}

func (i Icon) validate() (pngBytes int, err error) {
	if len(i.PNG) > 0 && i.Symbol != "" {
		return 0, invalid("an icon is a png or a symbol, not both")
	}
	if i.Symbol != "" {
		if len(i.Symbol) > MaxSymbolBytes {
			return 0, invalid("symbol name longer than %d bytes", MaxSymbolBytes)
		}
		for _, r := range i.Symbol {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
				return 0, invalid("symbol name has a character outside [A-Za-z0-9._-]")
			}
		}
		return 0, nil
	}
	if len(i.PNG) == 0 {
		return 0, nil
	}
	if len(i.PNG) > MaxIconBytes {
		return 0, invalid("png larger than %d bytes", MaxIconBytes)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(i.PNG))
	if err != nil {
		return 0, invalid("png: %v", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > MaxIconPixels || cfg.Height > MaxIconPixels {
		return 0, invalid("png is %dx%d pixels, at most %dx%d", cfg.Width, cfg.Height, MaxIconPixels, MaxIconPixels)
	}
	return len(i.PNG), nil
}

func checkText(field, s string, max int, required bool) error {
	if required && s == "" {
		return invalid("%s is empty", field)
	}
	if !utf8.ValidString(s) {
		return invalid("%s is not valid UTF-8", field)
	}
	if utf8.RuneCountInString(s) > max {
		return invalid("%s longer than %d characters", field, max)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return invalid("%s has a control character", field)
		}
	}
	return nil
}

// Side is one of the two ears of the notch.
type Side int

// The ears.
const (
	Left Side = iota
	Right
)

func (s Side) String() string {
	switch s {
	case Left:
		return "left"
	case Right:
		return "right"
	}
	return fmt.Sprintf("Side(%d)", int(s))
}

func (s Side) valid() bool { return s == Left || s == Right }

// Ear is what one ear shows: a small icon, a short text, a badge. The zero Ear
// clears it.
type Ear struct {
	Icon  Icon
	Text  string
	Badge string
}

// IsZero reports an Ear that clears its side.
func (e Ear) IsZero() bool { return e.Icon.IsZero() && e.Text == "" && e.Badge == "" }

// Validate checks an ear against the limits.
func (e Ear) Validate() error {
	if err := e.Icon.Validate(); err != nil {
		return err
	}
	if err := checkText("text", e.Text, MaxTextRunes, false); err != nil {
		return err
	}
	return checkText("badge", e.Badge, MaxBadgeRunes, false)
}

func earEqual(a, b Ear) bool {
	return a.Text == b.Text && a.Badge == b.Badge && a.Icon.Symbol == b.Icon.Symbol && bytes.Equal(a.Icon.PNG, b.Icon.PNG)
}

// MenuItem is a row of a menu; Submenu makes it open a second level.
type MenuItem struct {
	ID       string
	Label    string
	Icon     Icon
	Submenu  []MenuItem
	Disabled bool
}

// ValidateMenu checks a whole menu: row counts, depth, id uniqueness, text and
// the icon bytes of every row together.
func ValidateMenu(items []MenuItem) error {
	if len(items) == 0 {
		return invalid("a menu needs at least one row")
	}
	total, iconBytes := 0, 0
	seen := map[string]struct{}{}
	var walk func(level []MenuItem, depth int) error
	walk = func(level []MenuItem, depth int) error {
		if len(level) > MaxRowsPerLevel {
			return invalid("a menu level has at most %d rows", MaxRowsPerLevel)
		}
		for _, it := range level {
			if total++; total > MaxMenuItems {
				return invalid("a menu has at most %d rows in all", MaxMenuItems)
			}
			if err := checkText("item id", it.ID, MaxIDBytes, true); err != nil {
				return err
			}
			if len(it.ID) > MaxIDBytes {
				return invalid("item id longer than %d bytes", MaxIDBytes)
			}
			if _, dup := seen[it.ID]; dup {
				return invalid("item id %q is used twice", it.ID)
			}
			seen[it.ID] = struct{}{}
			if err := checkText("item label", it.Label, MaxTextRunes, true); err != nil {
				return err
			}
			n, err := it.Icon.validate()
			if err != nil {
				return err
			}
			if iconBytes += n; iconBytes > MaxRequestIcons {
				return invalid("icons of one menu larger than %d bytes", MaxRequestIcons)
			}
			if len(it.Submenu) > 0 {
				if depth >= 1 {
					return invalid("menus nest one level deep")
				}
				if err := walk(it.Submenu, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(items, 0)
}

// Notification is a queued notice in the notch. Progress, when not nil, adds a
// bar (0..1).
type Notification struct {
	Text     string
	Subtitle string
	Duration time.Duration // 0 = the daemon's default
	Progress *float64
}

// Validate checks a notification against the limits.
func (n Notification) Validate() error {
	if err := checkText("text", n.Text, MaxTextRunes, true); err != nil {
		return err
	}
	if err := checkText("subtitle", n.Subtitle, MaxTextRunes, false); err != nil {
		return err
	}
	// 0 means the daemon's default; a positive sub-millisecond value would be
	// silently turned into it, so it is refused instead.
	if n.Duration < 0 || n.Duration > MaxNotification || (n.Duration > 0 && n.Duration < time.Millisecond) {
		return invalid("duration outside {0} and [1ms, %v]", MaxNotification)
	}
	if n.Progress != nil && !(*n.Progress >= 0 && *n.Progress <= 1) { // also false for NaN
		return invalid("progress outside [0, 1]")
	}
	return nil
}

func validateApp(app string) error { return checkText("app", app, MaxAppRunes, true) }

func validateMenuTimeout(d time.Duration) error {
	if d < 0 || d > MaxMenuTimeout || (d > 0 && d < time.Second) {
		return invalid("menu timeout outside {0} and [1s, %v]", MaxMenuTimeout)
	}
	return nil
}
