//go:build unix

package supervise

import (
	"encoding/json"
	"testing"
	"time"
)

func gaveUpEvent() Event {
	return Event{
		Exit:    &Exit{Code: 255, Uptime: Millis(1500 * time.Millisecond), Error: ""},
		At:      time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC),
		Kind:    GaveUp,
		Name:    "queue",
		PID:     42,
		Reason:  "",
		Paths:   nil,
		Delay:   0,
		Crashes: maxCrashes,
		Stderr:  []string{"PHP Parse error", "in app/Foo.php"},
	}
}

func TestEventJSONIsFlatSnakeCase(t *testing.T) {
	t.Parallel()

	want := `{"exit_code":255,"uptime_ms":1500,"at":"2026-03-04T05:06:07Z","event":"gave_up","name":"queue",` +
		`"pid":42,"crashes":5,"stderr":["PHP Parse error","in app/Foo.php"]}`
	if got := jsonOf(t, gaveUpEvent()); got != want {
		t.Fatalf("json %s, want %s", got, want)
	}
}

func TestEventJSONOmitsAbsentExitAndDelayInMilliseconds(t *testing.T) {
	t.Parallel()

	event := gaveUpEvent()
	event.Kind = Backoff
	event.Exit = nil
	event.PID = 0
	event.Stderr = nil
	event.Delay = Millis(2 * time.Second)

	if got, want := jsonOf(t, event), `{"at":"2026-03-04T05:06:07Z","event":"backoff","name":"queue",`+
		`"delay_ms":2000,"crashes":5}`; got != want {
		t.Fatalf("json %s, want %s", got, want)
	}
}

func TestEventStringRendersSetFields(t *testing.T) {
	t.Parallel()

	want := "queue: gave_up pid=42 exit_code=255 uptime=1.5s crashes=5\n  | PHP Parse error\n  | in app/Foo.php"
	if got := gaveUpEvent().String(); got != want {
		t.Fatalf("string %q, want %q", got, want)
	}
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()

	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %v: %v", v, err)
	}

	return string(encoded)
}
