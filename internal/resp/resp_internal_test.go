package resp

import (
	"bufio"
	"errors"
	"reflect"
	"strings"
	"testing"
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

	replyErr, isReply := errors.AsType[*ReplyError](err)
	if !isReply || replyErr.Message != "ERR boom" {
		t.Fatalf("error reply = %v, want a ReplyError", err)
	}
}

// An error element fails its array only after the whole array is read, so the
// next reply on the stream still decodes.
func TestReadReplyArrayWithErrorStaysInSync(t *testing.T) {
	t.Parallel()

	reader := bufio.NewReader(strings.NewReader("*2\r\n-ERR inner\r\n:1\r\n+NEXT\r\n"))

	_, err := readReply(reader)

	if _, isReply := errors.AsType[*ReplyError](err); !isReply {
		t.Fatalf("array with error element = %v, want a ReplyError", err)
	}

	next, err := readReply(reader)
	if err != nil || next != "NEXT" {
		t.Fatalf("reply after the array = %v, %v; want NEXT", next, err)
	}
}
