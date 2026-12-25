package api

import (
	"net"
	"sync"
)

// limitListener accepts at most a fixed number of connections at one time. While that many
// are open, further clients wait in the accept queue of the operating system: the server
// spends no memory and no goroutine on them until one of the open connections has ended.
type limitListener struct {
	net.Listener
	slots chan struct{} // one token per open connection
	done  chan struct{} // closed when the listener is closed
	once  sync.Once
}

// newLimitListener wraps l so that at most n connections are open at one time.
func newLimitListener(l net.Listener, n int) *limitListener {
	return &limitListener{Listener: l, slots: make(chan struct{}, max(1, n)), done: make(chan struct{})}
}

// Accept waits for a free place, then for a connection. The place is given back when the
// connection is closed.
func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitConn{Conn: c, release: func() { <-l.slots }}, nil
}

// Close stops accepting. Connections that are open stay open.
func (l *limitListener) Close() error {
	err := l.Listener.Close()
	l.once.Do(func() { close(l.done) })
	return err
}

// limitConn is a connection that holds a place of a limitListener until it is closed.
type limitConn struct {
	net.Conn
	once    sync.Once
	release func()
}

// Close closes the connection and gives its place back, once.
func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
