package resp

import (
	"bufio"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/resp/resptest"
)

const dialContextLife = 50 * time.Millisecond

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

	conn := dialTest(t, srv)

	replies, err := conn.Do(t.Context(), []string{"SET", "a", "1"}, []string{"LLEN", "a"}, []string{"DBSIZE"})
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

func testTarget(srv *resptest.Server) Target {
	return Target{Addr: srv.Addr(), Username: "", Password: "", DB: 0}
}

func dialTest(t *testing.T, srv *resptest.Server) *Conn {
	t.Helper()

	conn, err := Dial(t.Context(), testTarget(srv))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	return conn
}

func TestConnOutlivesTheDialContext(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)

	dialCtx, cancel := context.WithTimeout(t.Context(), dialContextLife)
	defer cancel()

	conn, err := Dial(dialCtx, testTarget(srv))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	<-dialCtx.Done()

	got, err := conn.Cmd(t.Context(), "PING")
	if err != nil || got != "PONG" {
		t.Fatalf("PING after the dial context ended = %v, %v; want PONG", got, err)
	}
}

func TestCancelledCallLeavesTheConnUsable(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)
	conn := dialTest(t, srv)

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := conn.Cmd(cancelled, "PING")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("PING with a cancelled context = %v, want context.Canceled", err)
	}

	got, err := conn.Cmd(t.Context(), "PING")
	if err != nil || got != "PONG" {
		t.Fatalf("PING after a cancelled call = %v, %v; want PONG", got, err)
	}
}

func TestConfigGetAndSetThroughCmd(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)
	conn := dialTest(t, srv)

	_, err := conn.Cmd(t.Context(), "CONFIG", "SET", resptest.NotifyKeyspaceEvents, "Kl")
	if err != nil {
		t.Fatalf("CONFIG SET: %v", err)
	}

	got, err := conn.Cmd(t.Context(), "CONFIG", "GET", resptest.NotifyKeyspaceEvents)
	if err != nil || !reflect.DeepEqual(got, []any{resptest.NotifyKeyspaceEvents, "Kl"}) {
		t.Fatalf("CONFIG GET = %v, %v; want the name and Kl", got, err)
	}
}

func TestPSubscribeReceivesMatchingMessages(t *testing.T) {
	t.Parallel()

	const pattern = "__keyspace@0__:queues:*"

	srv := resptest.Start(t)
	srv.SetConfig(resptest.NotifyKeyspaceEvents, "Kl")

	sub, err := PSubscribe(t.Context(), testTarget(srv), pattern)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = sub.Close() })

	srv.RPush("cache:x", "ignored")
	srv.RPush("queues:default", "job")

	got, err := sub.Receive(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	want := Message{Pattern: pattern, Channel: "__keyspace@0__:queues:default", Payload: "rpush"}
	if got != want {
		t.Fatalf("Receive = %+v, want %+v", got, want)
	}
}

func TestReceiveEndsWithItsContext(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)

	sub, err := PSubscribe(t.Context(), testTarget(srv), "*")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = sub.Close() })

	ctx, cancel := context.WithCancel(t.Context())
	timer := time.AfterFunc(dialContextLife, cancel)

	defer timer.Stop()

	_, err = sub.Receive(ctx)
	if err == nil || ctx.Err() == nil {
		t.Fatalf("Receive = %v before its context was cancelled, want an error after", err)
	}
}
