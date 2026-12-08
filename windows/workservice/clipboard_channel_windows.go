package workservice

import (
	"io"
	"net"
	"time"

	"deskferry/internal/screenview"
)

func closeLocalConn(conn net.Conn) {
	if conn != nil {
		_ = conn.Close()
	}
}

// connectClipboardChannel reads a clipboard channel's first line from the
// relay, which names its screen session, connects the channel to that
// session's capture helper through its local pipes, and passes the line on.
func connectClipboardChannel(stream net.Conn) (net.Conn, error) {
	_ = stream.SetReadDeadline(time.Now().Add(30 * time.Second))
	token, line, err := screenview.ReadClipboardToken(stream)
	_ = stream.SetReadDeadline(time.Time{})
	if err != nil {
		return nil, err
	}
	pipes, err := screenview.DialClipboardPipes(token)
	if err != nil {
		return nil, err
	}
	if _, err := pipes.Write(line); err != nil {
		pipes.Close()
		return nil, err
	}
	return &clipboardPipeConn{ReadWriteCloser: pipes}, nil
}

// clipboardPipeConn is the helper's end of a clipboard channel as a net.Conn
// for the relay pipe.
type clipboardPipeConn struct {
	io.ReadWriteCloser
}

func (c *clipboardPipeConn) LocalAddr() net.Addr              { return clipboardAddr{} }
func (c *clipboardPipeConn) RemoteAddr() net.Addr             { return clipboardAddr{} }
func (c *clipboardPipeConn) SetDeadline(time.Time) error      { return nil }
func (c *clipboardPipeConn) SetReadDeadline(time.Time) error  { return nil }
func (c *clipboardPipeConn) SetWriteDeadline(time.Time) error { return nil }

type clipboardAddr struct{}

func (clipboardAddr) Network() string { return "pipe" }
func (clipboardAddr) String() string  { return "screen session clipboard" }
