package notch

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"math"
	"strings"
	"testing"
	"time"
)

func pngOf(t testing.TB, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func wantInvalid(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("%s: err = %v, want ErrInvalid", what, err)
	}
}

func TestIconValidate(t *testing.T) {
	ok := []Icon{{}, Symbol("bolt.fill"), {PNG: pngOf(t, 128, 128)}, {PNG: pngOf(t, 1, 1)}}
	for i, ic := range ok {
		if err := ic.Validate(); err != nil {
			t.Errorf("ok icon %d: %v", i, err)
		}
	}
	// A real header, so that only its size can refuse it.
	big := append(pngOf(t, 8, 8), make([]byte, MaxIconBytes)...)
	for name, c := range map[string]struct {
		ic   Icon
		want string
	}{
		"huge png":  {Icon{PNG: big}, "larger than"},
		"not a png": {Icon{PNG: []byte("GIF89a")}, "png:"},
	} {
		if err := c.ic.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want a message with %q", name, err, c.want)
		}
	}
	bad := map[string]Icon{
		"both":        {PNG: pngOf(t, 8, 8), Symbol: "x"},
		"long symbol": Symbol(strings.Repeat("a", MaxSymbolBytes+1)),
		"bad symbol":  Symbol("bolt fill"),
		"huge png":    {PNG: big},
		"not a png":   {PNG: []byte("GIF89a")},
		"wide":        {PNG: pngOf(t, 129, 8)},
		"tall":        {PNG: pngOf(t, 8, 129)},
	}
	for name, ic := range bad {
		wantInvalid(t, name, ic.Validate())
	}
	if !(Icon{}).IsZero() || Symbol("x").IsZero() || (Icon{PNG: []byte{1}}).IsZero() {
		t.Error("IsZero")
	}
}

func TestEarValidate(t *testing.T) {
	if err := (Ear{Icon: Symbol("bolt"), Text: strings.Repeat("é", MaxTextRunes), Badge: "12345678"}).Validate(); err != nil {
		t.Fatal(err)
	}
	for name, e := range map[string]Ear{
		"icon":      {Icon: Symbol("a b")},
		"long text": {Text: strings.Repeat("a", MaxTextRunes+1)},
		"control":   {Text: "a\x1bb"},
		"utf8":      {Text: "a\xffb"},
		"badge":     {Badge: "123456789"},
	} {
		wantInvalid(t, name, e.Validate())
	}
	if !(Ear{}).IsZero() || (Ear{Badge: "1"}).IsZero() || (Ear{Text: "1"}).IsZero() || (Ear{Icon: Symbol("x")}).IsZero() {
		t.Error("IsZero")
	}
	a, b := Ear{Text: "a", Icon: Symbol("x")}, Ear{Text: "a", Icon: Symbol("x")}
	if !earEqual(a, b) || earEqual(a, Ear{Text: "b", Icon: Symbol("x")}) || earEqual(a, Ear{Text: "a"}) {
		t.Error("earEqual")
	}
}

func rows(n int, prefix string) []MenuItem {
	out := make([]MenuItem, n)
	for i := range out {
		out[i] = MenuItem{ID: prefix + string(rune('a'+i%26)) + string(rune('a'+i/26)), Label: "row"}
	}
	return out
}

func TestValidateMenu(t *testing.T) {
	good := []MenuItem{{ID: "a", Label: "A", Icon: Symbol("bolt"), Submenu: []MenuItem{{ID: "a1", Label: "A1", Disabled: true}}}, {ID: "b", Label: "B"}}
	if err := ValidateMenu(good); err != nil {
		t.Fatal(err)
	}
	if err := ValidateMenu(rows(MaxRowsPerLevel, "")); err != nil {
		t.Fatal(err)
	}
	// 6 parents of 12 children each is 78 rows in all: over MaxMenuItems.
	var many []MenuItem
	for i := range 6 {
		p := rows(1, string(rune('p'+i)))[0]
		p.Submenu = rows(MaxRowsPerLevel, string(rune('p'+i))+"-")
		many = append(many, p)
	}
	deep := []MenuItem{{ID: "a", Label: "A", Submenu: []MenuItem{{ID: "b", Label: "B", Submenu: []MenuItem{{ID: "c", Label: "C"}}}}}}
	bigIcons := make([]MenuItem, 5)
	for i := range bigIcons {
		// each 40 KiB of PNG-looking bytes would fail the header read, so use a
		// real 128x128 PNG padded by a trailing chunk-less tail: still under
		// MaxIconBytes each, and 5 x ~60 KiB > MaxRequestIcons.
		bigIcons[i] = MenuItem{ID: string(rune('a' + i)), Label: "x", Icon: Icon{PNG: append(pngOf(t, 128, 128), make([]byte, 60<<10)...)}}
	}
	for name, m := range map[string][]MenuItem{
		"empty":       nil,
		"13 rows":     rows(MaxRowsPerLevel+1, ""),
		"too many":    many,
		"duplicate":   {{ID: "a", Label: "A"}, {ID: "a", Label: "B"}},
		"no id":       {{Label: "A"}},
		"long id":     {{ID: strings.Repeat("a", MaxIDBytes+1), Label: "A"}},
		"id bytes":    {{ID: strings.Repeat("é", MaxIDBytes/2+1), Label: "A"}},
		"no label":    {{ID: "a"}},
		"bad icon":    {{ID: "a", Label: "A", Icon: Symbol("a b")}},
		"too deep":    deep,
		"bad child":   {{ID: "a", Label: "A", Submenu: []MenuItem{{ID: "b"}}}},
		"icons bytes": bigIcons,
	} {
		wantInvalid(t, name, ValidateMenu(m))
	}
}

func TestNotificationValidate(t *testing.T) {
	half, nan, over := 0.5, math.NaN(), 1.5
	if err := (Notification{Text: "t", Subtitle: "s", Duration: MaxNotification, Progress: &half}).Validate(); err != nil {
		t.Fatal(err)
	}
	for name, n := range map[string]Notification{
		"empty":    {},
		"subtitle": {Text: "t", Subtitle: strings.Repeat("a", MaxTextRunes+1)},
		"long":     {Text: "t", Duration: MaxNotification + time.Millisecond},
		"negative": {Text: "t", Duration: -time.Second},
		"nan":      {Text: "t", Progress: &nan},
		"over":     {Text: "t", Progress: &over},
	} {
		wantInvalid(t, name, n.Validate())
	}
}

func TestValidateAppAndTimeout(t *testing.T) {
	wantInvalid(t, "empty app", validateApp(""))
	wantInvalid(t, "long app", validateApp(strings.Repeat("a", MaxAppRunes+1)))
	if validateApp("ok") != nil || validateMenuTimeout(0) != nil || validateMenuTimeout(MaxMenuTimeout) != nil {
		t.Error("valid refused")
	}
	wantInvalid(t, "timeout", validateMenuTimeout(MaxMenuTimeout+1))
	wantInvalid(t, "negative timeout", validateMenuTimeout(-1))
}

func TestStringsAndSets(t *testing.T) {
	for s, want := range map[Status]string{Stopped: "stopped", Connecting: "connecting", Attached: "attached", Unavailable: "unavailable", Status(9): "Status(?)"} {
		if s.String() != want {
			t.Errorf("%d: %q", int(s), s.String())
		}
	}
	if Left.String() != "left" || Right.String() != "right" || Side(7).String() != "Side(7)" {
		t.Error("Side.String")
	}
	var ss SideSet
	ss = ss.with(Right)
	if ss.Has(Left) || !ss.Has(Right) || ss.Has(Side(9)) || ss.without(Right).Has(Right) {
		t.Error("SideSet")
	}
}

func FuzzIconValidate(f *testing.F) {
	f.Add([]byte("\x89PNG\r\n\x1a\n"), "bolt")
	f.Add([]byte{}, "a b")
	f.Fuzz(func(t *testing.T, b []byte, sym string) {
		_ = Icon{PNG: b}.Validate()
		_ = Icon{Symbol: sym}.Validate()
		_ = ValidateMenu([]MenuItem{{ID: sym, Label: sym, Icon: Icon{PNG: b}}})
		_ = Ear{Text: sym, Badge: sym}.Validate()
	})
}
