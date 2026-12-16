// Package resp is a small RESP2 client: just enough Redis to inspect cache and
// queue state without a Redis dependency, which would grow a binary kept
// deliberately small.
package resp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// Conn is one connection to a Redis server. It is not safe for concurrent use.
type Conn struct {
	conn net.Conn
	r    *bufio.Reader
}

// Target is where and as whom to connect to one Redis database.
type Target struct {
	Addr     string
	Username string // Redis 6+ ACL user; empty authenticates as default
	Password string
	DB       int
}

// Reply is one command's outcome in a pipeline: its decoded value, or the
// error reply the server sent for it.
type Reply struct {
	Value any
	Err   error
}

// ReplyError is an error reply sent by the server. The connection stays usable
// after one.
type ReplyError struct {
	Message string
}

// Error reads as "redis: <message>".
func (e *ReplyError) Error() string { return "redis: " + e.Message }

const (
	// ioTimeout bounds a connection's reads and writes when the context
	// carries no deadline of its own.
	ioTimeout = 30 * time.Second
	// dialTimeout bounds connecting, so a firewalled port fails fast.
	dialTimeout = 5 * time.Second
	// crlfLen is the length of the CRLF that terminates every RESP line.
	crlfLen = 2
	// minLineLen is the shortest valid RESP line: a type byte plus CRLF.
	minLineLen = 1 + crlfLen
	// scanBatch is the COUNT hint each SCAN step sends.
	scanBatch = "200"
)

var (
	errShortReply  = errors.New("short RESP reply")
	errUnknownType = errors.New("unknown RESP type")
)

// Dial connects, authenticates and selects the target database. Every failure
// names the address, since that is what a user needs to fix.
func Dial(ctx context.Context, target Target) (*Conn, error) {
	var dialer net.Dialer

	dialer.Timeout = dialTimeout

	netConn, err := dialer.DialContext(ctx, "tcp", target.Addr)
	if err != nil {
		return nil, fmt.Errorf("redis connect (%s): %w", target.Addr, err)
	}
	// The dial honors ctx, but reads on the open socket don't; a deadline
	// keeps an unresponsive server from hanging the caller.
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(ioTimeout)
	}

	err = netConn.SetDeadline(deadline)
	if err != nil {
		_ = netConn.Close()

		return nil, fmt.Errorf("redis connect (%s): %w", target.Addr, err)
	}

	client := &Conn{conn: netConn, r: bufio.NewReader(netConn)}

	err = client.handshake(target)
	if err != nil {
		_ = client.Close()

		return nil, fmt.Errorf("redis connect (%s): %w", target.Addr, err)
	}

	return client, nil
}

// Close closes the connection.
func (c *Conn) Close() error {
	err := c.conn.Close()
	if err != nil {
		return fmt.Errorf("close redis connection: %w", err)
	}

	return nil
}

// handshake authenticates and selects the target database, as needed.
func (c *Conn) handshake(target Target) error {
	if target.Password != "" {
		auth := []string{"AUTH", target.Password}
		if target.Username != "" {
			auth = []string{"AUTH", target.Username, target.Password}
		}

		_, err := c.Cmd(auth...)
		if err != nil {
			return err
		}
	}

	if target.DB != 0 {
		_, err := c.Cmd("SELECT", strconv.Itoa(target.DB))
		if err != nil {
			return err
		}
	}

	return nil
}

// Cmd sends one command and returns the decoded reply (string, int64, nil, or
// []any for arrays). An error reply is returned as a *ReplyError.
func (c *Conn) Cmd(args ...string) (any, error) {
	replies, err := c.Do(args)
	if err != nil {
		return nil, err
	}

	return replies[0].Value, replies[0].Err
}

// Do pipelines cmds: it writes them all, then reads one reply per command, in
// order. An error reply lands in its command's Reply and leaves the others
// intact; the returned error is for a failure that breaks the connection.
func (c *Conn) Do(cmds ...[]string) ([]Reply, error) {
	var wire strings.Builder

	for _, args := range cmds {
		writeCommand(&wire, args)
	}

	_, err := io.WriteString(c.conn, wire.String())
	if err != nil {
		return nil, fmt.Errorf("send redis commands: %w", err)
	}

	replies := make([]Reply, len(cmds))
	for i := range replies {
		val, err := readReply(c.r)

		var replyErr *ReplyError
		if err != nil && !errors.As(err, &replyErr) {
			return nil, err
		}

		replies[i] = Reply{Value: val, Err: err}
	}

	return replies, nil
}

// writeCommand appends one command to wire as a RESP array of bulk strings.
func writeCommand(wire *strings.Builder, args []string) {
	fmt.Fprintf(wire, "*%d\r\n", len(args))

	for _, a := range args {
		fmt.Fprintf(wire, "$%d\r\n%s\r\n", len(a), a)
	}
}

// readReply decodes one RESP2 reply. An error reply comes back as a
// *ReplyError after it has been read in full, so the stream stays in sync;
// any other error leaves the stream unusable.
func readReply(reader *bufio.Reader) (any, error) {
	line, err := reader.ReadString('\n')
	if err != nil {
		return nil, fmt.Errorf("read RESP reply: %w", err)
	}

	if len(line) < minLineLen {
		return nil, fmt.Errorf("%w %q", errShortReply, line)
	}

	typ, body := line[0], strings.TrimRight(line[1:], "\r\n")
	switch typ {
	case '+':
		return body, nil
	case '-':
		return nil, &ReplyError{Message: body}
	case ':':
		num, err := strconv.ParseInt(body, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse RESP integer: %w", err)
		}

		return num, nil
	case '$':
		return readBulk(reader, body)
	case '*':
		return readArray(reader, body)
	default:
		return nil, fmt.Errorf("%w %q", errUnknownType, typ)
	}
}

// readBulk reads a bulk string's payload, given its length header.
func readBulk(reader *bufio.Reader, header string) (any, error) {
	size, err := strconv.Atoi(header)
	if err != nil {
		return nil, fmt.Errorf("parse RESP bulk length: %w", err)
	}

	if size < 0 {
		return nil, nil //nolint:nilnil // a null bulk string is a valid reply (missing key), not an error
	}

	buf := make([]byte, size+crlfLen) // value + trailing CRLF

	_, err = io.ReadFull(reader, buf)
	if err != nil {
		return nil, fmt.Errorf("read RESP bulk string: %w", err)
	}

	return string(buf[:size]), nil
}

// readArray reads an array's elements, given its length header. An element
// that is an error reply fails the array, but only after every element has
// been read.
func readArray(reader *bufio.Reader, header string) (any, error) {
	size, err := strconv.Atoi(header)
	if err != nil {
		return nil, fmt.Errorf("parse RESP array length: %w", err)
	}

	if size < 0 {
		return nil, nil //nolint:nilnil // a null array is a valid reply, not an error
	}

	var firstReplyErr *ReplyError

	arr := make([]any, size)
	for i := range arr {
		arr[i], err = readReply(reader)
		if err == nil {
			continue
		}

		var replyErr *ReplyError
		if !errors.As(err, &replyErr) {
			return nil, err
		}

		if firstReplyErr == nil {
			firstReplyErr = replyErr
		}
	}

	if firstReplyErr != nil {
		return nil, firstReplyErr
	}

	return arr, nil
}

// ── typed helpers ────────────────────────────────────────────────────────────

// Get returns a string key's value and whether the key exists.
func (c *Conn) Get(key string) (string, bool, error) {
	reply, err := c.Cmd("GET", key)
	if err != nil {
		return "", false, err
	}

	if reply == nil {
		return "", false, nil
	}

	return fmt.Sprint(reply), true, nil
}

// Int sends a command whose reply is an integer; a reply of any other type
// reads as 0.
func (c *Conn) Int(args ...string) (int64, error) {
	v, err := c.Cmd(args...)
	if err != nil {
		return 0, err
	}

	num, ok := v.(int64)
	if !ok {
		return 0, nil
	}

	return num, nil
}

// Scan returns up to limit keys matching pattern via a bounded SCAN walk.
func (c *Conn) Scan(pattern string, limit int) ([]string, error) {
	cursor := "0"

	var keys []string

	for {
		reply, err := c.Cmd("SCAN", cursor, "MATCH", pattern, "COUNT", scanBatch)
		if err != nil {
			return nil, err
		}

		arr, ok := reply.([]any)
		if !ok || len(arr) != 2 {
			return keys, nil
		}

		cursor = fmt.Sprint(arr[0])
		if batch, ok := arr[1].([]any); ok {
			for _, k := range batch {
				keys = append(keys, fmt.Sprint(k))
				if len(keys) >= limit {
					return keys, nil
				}
			}
		}

		if cursor == "0" {
			return keys, nil
		}
	}
}

// LRange returns up to limit elements from the head of a list.
func (c *Conn) LRange(key string, limit int) ([]string, error) {
	reply, err := c.Cmd("LRANGE", key, "0", strconv.Itoa(limit-1))
	if err != nil {
		return nil, err
	}

	arr, ok := reply.([]any)
	if !ok {
		return []string{}, nil
	}

	out := make([]string, 0, len(arr))
	for _, v := range arr {
		out = append(out, fmt.Sprint(v))
	}

	return out, nil
}
