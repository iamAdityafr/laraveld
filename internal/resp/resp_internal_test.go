package resp

import (
	"bufio"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/resp/resptest"
)

func decode(t *testing.T, wire string) any {
	t.Helper()

	v, err := readReply(bufio.NewReader(strings.NewReader(wire)))
	if err != nil {
		t.Fatalf("readReply(%q): %v", wire, err)
	}

	return v
}

func TestReadReply(t *testing.T) {
	t.Parallel()

	if got := decode(t, "+OK\r\n"); got != "OK" {
		t.Fatalf("simple string: %v", got)
	}

	if got := decode(t, ":42\r\n"); got != int64(42) {
		t.Fatalf("integer: %v", got)
	}

	if got := decode(t, "$3\r\nfoo\r\n"); got != "foo" {
		t.Fatalf("bulk: %v", got)
	}

	if got := decode(t, "$-1\r\n"); got != nil {
		t.Fatalf("null bulk: %v", got)
	}

	if got := decode(t, "*2\r\n$3\r\nfoo\r\n:7\r\n"); !reflect.DeepEqual(got, []any{"foo", int64(7)}) {
		t.Fatalf("array: %v", got)
	}

	_, err := readReply(bufio.NewReader(strings.NewReader("-ERR boom\r\n")))

	var replyErr *ReplyError
	if !errors.As(err, &replyErr) || replyErr.Message != "ERR boom" {
		t.Fatalf("error reply = %v, want a ReplyError", err)
	}
}

// An error element fails its array only after the whole array is read, so the
// next reply on the stream still decodes.
func TestReadReplyArrayWithErrorStaysInSync(t *testing.T) {
	t.Parallel()

	reader := bufio.NewReader(strings.NewReader("*2\r\n-ERR inner\r\n:1\r\n+NEXT\r\n"))

	_, err := readReply(reader)

	var replyErr *ReplyError
	if !errors.As(err, &replyErr) {
		t.Fatalf("array with error element = %v, want a ReplyError", err)
	}

	next, err := readReply(reader)
	if err != nil || next != "NEXT" {
		t.Fatalf("reply after the array = %v, %v; want NEXT", next, err)
	}
}

func TestDoPipelinesInOrder(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)

	conn, err := Dial(t.Context(), Target{Addr: srv.Addr(), Username: "", Password: "", DB: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	replies, err := conn.Do([]string{"SET", "a", "1"}, []string{"LLEN", "a"}, []string{"DBSIZE"})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}

	if len(replies) != 3 {
		t.Fatalf("got %d replies, want 3", len(replies))
	}

	if replies[0].Err != nil || replies[0].Value != "OK" {
		t.Errorf("reply 1 = %+v, want OK", replies[0])
	}

	var replyErr *ReplyError
	if !errors.As(replies[1].Err, &replyErr) || !strings.HasPrefix(replyErr.Message, "WRONGTYPE") {
		t.Errorf("reply 2 = %+v, want the WRONGTYPE error reply", replies[1])
	}

	if replies[2].Err != nil || replies[2].Value != int64(1) {
		t.Errorf("reply 3 = %+v, want 1", replies[2])
	}

	if got := srv.RoundTrips(); got != 1 {
		t.Errorf("round trips = %d, want 1", got)
	}
}
