// Package resptest is an in-process Redis for tests: a RESP2 server on a
// loopback port that keeps strings, lists and sorted sets in memory and
// answers the commands the project's Redis client sends.
package resptest

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Server is a running fake Redis. Its methods are safe for concurrent use.
type Server struct {
	listener net.Listener

	mu         sync.Mutex
	strs       map[string]string
	lists      map[string][]string
	zsets      map[string]map[string]float64
	conns      map[net.Conn]struct{}
	roundTrips int
}

type handler func(s *Server, args []string) string

const (
	replyOK        = "+OK\r\n"
	replyQueued    = "+QUEUED\r\n"
	replyWrongType = "-WRONGTYPE Operation against a key holding the wrong kind of value\r\n"
	replySyntax    = "-ERR syntax error\r\n"
	cmdMulti       = "MULTI"
	cmdExec        = "EXEC"
	exclusivePre   = "("
)

var (
	errBadRequest = errors.New("malformed RESP request")
	errNotFloat   = errors.New("min or max is not a float")
)

var handlers = map[string]handler{
	"PING":   func(*Server, []string) string { return "+PONG\r\n" },
	"AUTH":   func(*Server, []string) string { return replyOK },
	"SELECT": func(*Server, []string) string { return replyOK },
	"SET":    (*Server).set,
	"GET":    (*Server).get,
	"DBSIZE": (*Server).dbsize,
	"LLEN":   (*Server).llen,
	"LRANGE": (*Server).lrange,
	"ZCARD":  (*Server).zcard,
	"ZCOUNT": (*Server).zcount,
}

var arity = map[string]int{
	"PING": 0, "SELECT": 1, "SET": 2, "GET": 1, "DBSIZE": 0,
	"LLEN": 1, "LRANGE": 3, "ZCARD": 1, "ZCOUNT": 3,
}

// Start runs a server until the test ends.
func Start(t testing.TB) *Server {
	t.Helper()

	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("resptest: listen: %v", err)
	}

	srv := &Server{
		listener: listener,
		strs:     map[string]string{},
		lists:    map[string][]string{},
		zsets:    map[string]map[string]float64{},
		conns:    map[net.Conn]struct{}{},
	}

	t.Cleanup(func() {
		_ = listener.Close()

		srv.DropConnections()
	})

	go srv.accept()

	return srv
}

// Addr is the host:port the server listens on.
func (s *Server) Addr() string { return s.listener.Addr().String() }

// Port is the port the server listens on.
func (s *Server) Port() string {
	_, port, _ := net.SplitHostPort(s.Addr())

	return port
}

// RoundTrips counts the batches of commands answered so far: each time the
// server has read every command a client sent and flushes the replies.
func (s *Server) RoundTrips() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.roundTrips
}

// DropConnections closes every open client connection, as a restarted server
// would.
func (s *Server) DropConnections() {
	s.mu.Lock()
	defer s.mu.Unlock()

	for conn := range s.conns {
		_ = conn.Close()
	}

	clear(s.conns)
}

// Set stores a string value.
func (s *Server) Set(key, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.strs[key] = value
}

// RPush appends values to a list.
func (s *Server) RPush(key string, values ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.lists[key] = append(s.lists[key], values...)
}

// Del removes key, whatever it holds.
func (s *Server) Del(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.strs, key)
	delete(s.lists, key)
	delete(s.zsets, key)
}

// ZAdd adds member to a sorted set with score.
func (s *Server) ZAdd(key string, score float64, member string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.zsets[key] == nil {
		s.zsets[key] = map[string]float64{}
	}

	s.zsets[key][member] = score
}

func (s *Server) accept() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}

		s.mu.Lock()
		s.conns[conn] = struct{}{}
		s.mu.Unlock()

		go s.serve(conn)
	}
}

func (s *Server) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()

	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)

	var queued [][]string

	inMulti := false

	for {
		args, err := readCommand(reader)
		if err != nil {
			return
		}

		name := strings.ToUpper(args[0])

		switch {
		case name == cmdMulti:
			inMulti, queued = true, nil
			_, _ = writer.WriteString(replyOK)
		case name == cmdExec:
			_, _ = writer.WriteString(s.exec(queued))
			inMulti, queued = false, nil
		case inMulti:
			queued = append(queued, args)
			_, _ = writer.WriteString(replyQueued)
		default:
			_, _ = writer.WriteString(s.run(args))
		}

		if reader.Buffered() > 0 {
			continue
		}

		s.mu.Lock()
		s.roundTrips++
		s.mu.Unlock()

		err = writer.Flush()
		if err != nil {
			return
		}
	}
}

func (s *Server) exec(cmds [][]string) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out strings.Builder

	fmt.Fprintf(&out, "*%d\r\n", len(cmds))

	for _, args := range cmds {
		out.WriteString(s.runLocked(args))
	}

	return out.String()
}

func (s *Server) run(args []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.runLocked(args)
}

func (s *Server) runLocked(args []string) string {
	name := strings.ToUpper(args[0])

	handle, ok := handlers[name]
	if !ok {
		return fmt.Sprintf("-ERR unknown command '%s'\r\n", args[0])
	}

	if want, fixed := arity[name]; fixed && len(args)-1 != want {
		return fmt.Sprintf("-ERR wrong number of arguments for '%s' command\r\n", args[0])
	}

	return handle(s, args[1:])
}

type kind int

const (
	kindNone kind = iota
	kindString
	kindList
	kindZSet
)

func (s *Server) kindOf(key string) kind {
	if _, ok := s.strs[key]; ok {
		return kindString
	}

	if _, ok := s.lists[key]; ok {
		return kindList
	}

	if _, ok := s.zsets[key]; ok {
		return kindZSet
	}

	return kindNone
}

func (s *Server) wrongType(key string, want kind) bool {
	got := s.kindOf(key)

	return got != kindNone && got != want
}

func (s *Server) set(args []string) string {
	delete(s.lists, args[0])
	delete(s.zsets, args[0])

	s.strs[args[0]] = args[1]

	return replyOK
}

func (s *Server) get(args []string) string {
	if s.wrongType(args[0], kindString) {
		return replyWrongType
	}

	val, ok := s.strs[args[0]]
	if !ok {
		return "$-1\r\n"
	}

	return bulk(val)
}

func (s *Server) dbsize([]string) string {
	return integer(len(s.strs) + len(s.lists) + len(s.zsets))
}

func (s *Server) llen(args []string) string {
	if s.wrongType(args[0], kindList) {
		return replyWrongType
	}

	return integer(len(s.lists[args[0]]))
}

func (s *Server) lrange(args []string) string {
	if s.wrongType(args[0], kindList) {
		return replyWrongType
	}

	list := s.lists[args[0]]

	start, errStart := strconv.Atoi(args[1])
	stop, errStop := strconv.Atoi(args[2])

	if errStart != nil || errStop != nil {
		return "-ERR value is not an integer or out of range\r\n"
	}

	start, stop = listIndex(start, len(list)), listIndex(stop, len(list))
	if stop >= len(list) {
		stop = len(list) - 1
	}

	if start > stop {
		return "*0\r\n"
	}

	var out strings.Builder

	fmt.Fprintf(&out, "*%d\r\n", stop-start+1)

	for _, item := range list[start : stop+1] {
		out.WriteString(bulk(item))
	}

	return out.String()
}

func listIndex(idx, length int) int {
	if idx < 0 {
		return max(length+idx, 0)
	}

	return idx
}

func (s *Server) zcard(args []string) string {
	if s.wrongType(args[0], kindZSet) {
		return replyWrongType
	}

	return integer(len(s.zsets[args[0]]))
}

func (s *Server) zcount(args []string) string {
	if s.wrongType(args[0], kindZSet) {
		return replyWrongType
	}

	low, err := parseBound(args[1])
	if err != nil {
		return "-ERR " + err.Error() + "\r\n"
	}

	high, err := parseBound(args[2])
	if err != nil {
		return "-ERR " + err.Error() + "\r\n"
	}

	count := 0

	for _, score := range s.zsets[args[0]] {
		if low.below(score) && high.above(score) {
			count++
		}
	}

	return integer(count)
}

type bound struct {
	value     float64
	exclusive bool
}

func parseBound(raw string) (bound, error) {
	text, exclusive := strings.CutPrefix(raw, exclusivePre)

	switch strings.ToLower(text) {
	case "-inf":
		return bound{value: math.Inf(-1), exclusive: exclusive}, nil
	case "+inf", "inf":
		return bound{value: math.Inf(1), exclusive: exclusive}, nil
	}

	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return bound{}, errNotFloat
	}

	return bound{value: value, exclusive: exclusive}, nil
}

func (b bound) below(score float64) bool {
	if b.exclusive {
		return b.value < score
	}

	return b.value <= score
}

func (b bound) above(score float64) bool {
	if b.exclusive {
		return score < b.value
	}

	return score <= b.value
}

func integer(n int) string { return ":" + strconv.Itoa(n) + "\r\n" }

func bulk(s string) string { return "$" + strconv.Itoa(len(s)) + "\r\n" + s + "\r\n" }

// readCommand reads one client command: an array of bulk strings.
func readCommand(reader *bufio.Reader) ([]string, error) {
	count, err := readHeader(reader, '*')
	if err != nil {
		return nil, err
	}

	if count < 1 {
		return nil, fmt.Errorf("%w: empty command", errBadRequest)
	}

	args := make([]string, count)
	for i := range args {
		size, err := readHeader(reader, '$')
		if err != nil {
			return nil, err
		}

		buf := make([]byte, size+len("\r\n"))

		_, err = io.ReadFull(reader, buf)
		if err != nil {
			return nil, fmt.Errorf("read RESP bulk string: %w", err)
		}

		args[i] = string(buf[:size])
	}

	return args, nil
}

func readHeader(reader *bufio.Reader, typ byte) (int, error) {
	line, err := reader.ReadString('\n')
	if err != nil {
		return 0, fmt.Errorf("read RESP header: %w", err)
	}

	body, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), string(typ))
	if !ok {
		return 0, fmt.Errorf("%w: want %q header, got %q", errBadRequest, typ, line)
	}

	n, err := strconv.Atoi(body)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%w: bad length in %q", errBadRequest, line)
	}

	return n, nil
}
