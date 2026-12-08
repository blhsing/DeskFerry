//go:build windows

// Package localscreen carries live screen sessions between processes on the
// same Windows PC over a named pipe, so an AI agent can use this PC's own
// screen without a relay. The Work service owns the pipe and pipes each
// accepted connection to the capture helper exactly as it pipes a relay
// session; the live protocol's room-password-derived key still authenticates
// both ends end to end.
package localscreen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// PipeName is the Work service's local screen pipe.
const PipeName = `\\.\pipe\DeskFerry-screen`

// pipeSDDL lets LocalSystem and Administrators use the pipe fully and lets
// interactively signed-in users (console or Remote Desktop) read and write
// it, but not create further instances; the owner (the program that created
// the pipe) may also add instances. Network logons are denied outright.
const pipeSDDL = "D:P(D;;GA;;;NU)(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;OW)(A;;0x12019b;;;IU)"

// ProtocolVersion is the version of the one-line reply that precedes the
// live protocol on the pipe.
const ProtocolVersion = 1

// Reply is the JSON line the Work service writes when a client connects,
// before any live protocol bytes.
type Reply struct {
	Version int    `json:"deskferry_local_screen"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	// Code is a stable reason for a refusal: access_denied, screen_view_off,
	// busy or unavailable.
	Code string `json:"code,omitempty"`
}

// Client describes the process at the other end of an accepted pipe.
type Client struct {
	ProcessID uint32
	SessionID uint32
	User      string
	// Admin is true when the client runs with an elevated administrator
	// token.
	Admin bool
}

// Authorize applies the local screen access rule: the client must run in the
// interactive session whose screen would be shared, unless it runs as an
// elevated administrator. screenSession is that session, or ok false when no
// user is signed in.
func Authorize(client Client, screenSession uint32, ok bool) error {
	if client.Admin {
		return nil
	}
	if !ok {
		return errors.New("no user is signed in to this PC's screen; only an administrator may connect now")
	}
	if client.SessionID != screenSession {
		return fmt.Errorf("only the user signed in to the shared screen (Windows session %d) or an administrator may connect; this program runs in session %d", screenSession, client.SessionID)
	}
	return nil
}

// Handler serves one accepted, still unanswered connection. It must write a
// Reply (with WriteReply) before anything else and close conn when done.
type Handler func(conn net.Conn, client Client)

// Listen accepts connections on the named pipe until ctx ends. It returns
// an error only when the first pipe instance cannot be created.
func Listen(ctx context.Context, name string, handle Handler) error {
	first, err := createInstance(name, true)
	if err != nil {
		return err
	}
	go func() {
		instance := first
		for {
			conn, client, err := accept(ctx, instance)
			if ctx.Err() != nil {
				closeAccepted(conn, instance)
				return
			}
			// Create the next instance while this one is still open, so the
			// pipe never disappears and no other program can take its name.
			next, createErr := createInstance(name, false)
			for createErr != nil {
				select {
				case <-ctx.Done():
					closeAccepted(conn, instance)
					return
				case <-time.After(time.Second):
				}
				next, createErr = createInstance(name, false)
			}
			switch {
			case conn == nil:
				windows.CloseHandle(instance)
			case err != nil:
				_ = WriteReply(conn, Reply{Code: "access_denied", Error: "could not identify the connecting program: " + err.Error()})
				_ = conn.Close()
			default:
				go handle(conn, client)
			}
			instance = next
		}
	}()
	return nil
}

// closeAccepted releases an accepted connection, or the bare instance when
// accept returned none.
func closeAccepted(conn net.Conn, instance windows.Handle) {
	if conn != nil {
		_ = conn.Close()
		return
	}
	windows.CloseHandle(instance)
}

func createInstance(name string, first bool) (windows.Handle, error) {
	sd, err := windows.SecurityDescriptorFromString(pipeSDDL)
	if err != nil {
		return windows.InvalidHandle, fmt.Errorf("local screen pipe security: %w", err)
	}
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	pathPtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return windows.InvalidHandle, err
	}
	flags := uint32(windows.PIPE_ACCESS_DUPLEX | windows.FILE_FLAG_OVERLAPPED)
	if first {
		// Fail rather than join a pipe someone else created first.
		flags |= windows.FILE_FLAG_FIRST_PIPE_INSTANCE
	}
	mode := uint32(windows.PIPE_TYPE_BYTE | windows.PIPE_READMODE_BYTE | windows.PIPE_WAIT | windows.PIPE_REJECT_REMOTE_CLIENTS)
	handle, err := windows.CreateNamedPipe(pathPtr, flags, mode, windows.PIPE_UNLIMITED_INSTANCES, 256<<10, 256<<10, 0, &attributes)
	if err != nil {
		return windows.InvalidHandle, fmt.Errorf("create local screen pipe %s: %w", name, err)
	}
	return handle, nil
}

// accept waits for a client on instance and identifies it. The handle is
// only handed to the Go runtime (os.NewFile) after the connection, so the
// overlapped wait here never reaches the runtime's completion port.
func accept(ctx context.Context, instance windows.Handle) (net.Conn, Client, error) {
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, Client{}, err
	}
	defer windows.CloseHandle(event)
	// The low bit of hEvent keeps the completion off any completion port.
	overlapped := windows.Overlapped{HEvent: event | 1}
	err = windows.ConnectNamedPipe(instance, &overlapped)
	switch {
	case err == nil, errors.Is(err, windows.ERROR_PIPE_CONNECTED):
	case errors.Is(err, windows.ERROR_IO_PENDING):
		done := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				_ = windows.CancelIoEx(instance, &overlapped)
			case <-done:
			}
		}()
		var transferred uint32
		err = windows.GetOverlappedResult(instance, &overlapped, &transferred, true)
		close(done)
		if err != nil {
			return nil, Client{}, err
		}
	default:
		return nil, Client{}, err
	}
	client, err := identify(instance)
	file := os.NewFile(uintptr(instance), "DeskFerry local screen pipe")
	return &pipeConn{file: file, local: pipeAddr("deskferry-local-screen"), remote: pipeAddr(fmt.Sprintf("local-pid-%d", client.ProcessID))}, client, err
}

var (
	kernel32                        = windows.NewLazySystemDLL("kernel32.dll")
	advapi32                        = windows.NewLazySystemDLL("advapi32.dll")
	procGetNamedPipeClientSessionID = kernel32.NewProc("GetNamedPipeClientSessionId")
	procGetNamedPipeServerSessionID = kernel32.NewProc("GetNamedPipeServerSessionId")
	procImpersonateNamedPipeClient  = advapi32.NewProc("ImpersonateNamedPipeClient")
)

func identify(pipe windows.Handle) (Client, error) {
	var client Client
	if err := windows.GetNamedPipeClientProcessId(pipe, &client.ProcessID); err != nil {
		return client, fmt.Errorf("client process: %w", err)
	}
	if ok, _, err := procGetNamedPipeClientSessionID.Call(uintptr(pipe), uintptr(unsafe.Pointer(&client.SessionID))); ok == 0 {
		return client, fmt.Errorf("client session: %w", err)
	}
	user, admin, err := clientIdentity(pipe)
	if err != nil {
		return client, err
	}
	client.User, client.Admin = user, admin
	return client, nil
}

// clientIdentity briefly impersonates the client (at the identification
// level the client allows) to read its token.
func clientIdentity(pipe windows.Handle) (string, bool, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if ok, _, err := procImpersonateNamedPipeClient.Call(uintptr(pipe)); ok == 0 {
		return "", false, fmt.Errorf("identify client: %w", err)
	}
	var token windows.Token
	openErr := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &token)
	if err := windows.RevertToSelf(); err != nil {
		// Never keep running as the client.
		panic(fmt.Sprintf("revert local screen client impersonation: %v", err))
	}
	if openErr != nil {
		return "", false, fmt.Errorf("client token: %w", openErr)
	}
	defer token.Close()
	return tokenIdentity(token)
}

func tokenIdentity(token windows.Token) (string, bool, error) {
	name := ""
	if tokenUser, err := token.GetTokenUser(); err == nil {
		if account, domain, _, lookupErr := tokenUser.User.Sid.LookupAccount(""); lookupErr == nil {
			name = domain + `\` + account
		} else {
			name = tokenUser.User.Sid.String()
		}
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return name, false, err
	}
	member, err := token.IsMember(admins)
	if err != nil {
		return name, false, fmt.Errorf("check administrator membership: %w", err)
	}
	return name, member && token.IsElevated(), nil
}

// WriteReply writes the connection reply line.
func WriteReply(w io.Writer, reply Reply) error {
	reply.Version = ProtocolVersion
	data, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

// Error is a refusal from the Work service.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// ErrUnavailable means no Work service serves the local screen pipe.
var ErrUnavailable = errors.New("this PC's DeskFerry Work service does not offer its screen locally")

// Dial connects to the local screen pipe and reads the Work service's reply.
// It refuses a pipe that is not served from Windows session 0, where
// services run, so a program in a user's session cannot pose as the Work
// service.
func Dial(ctx context.Context, name string, requireService bool) (net.Conn, error) {
	pathPtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	var handle windows.Handle
	for {
		handle, err = windows.CreateFile(pathPtr, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if err == nil {
			break
		}
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			return nil, ErrUnavailable
		}
		if !errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return nil, fmt.Errorf("open local screen pipe: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	if requireService {
		var serverSession uint32
		if ok, _, callErr := procGetNamedPipeServerSessionID.Call(uintptr(handle), uintptr(unsafe.Pointer(&serverSession))); ok == 0 {
			windows.CloseHandle(handle)
			return nil, fmt.Errorf("check local screen pipe owner: %w", callErr)
		} else if serverSession != 0 {
			windows.CloseHandle(handle)
			return nil, fmt.Errorf("the local screen pipe is served from Windows session %d, not by the DeskFerry Work service; refusing it", serverSession)
		}
	}
	file := os.NewFile(uintptr(handle), "DeskFerry local screen pipe")
	conn := &pipeConn{file: file, local: pipeAddr("local-client"), remote: pipeAddr("deskferry-local-screen")}
	if deadline, ok := ctx.Deadline(); ok {
		_ = file.SetReadDeadline(deadline)
	} else {
		_ = file.SetReadDeadline(time.Now().Add(30 * time.Second))
	}
	reply, err := readReply(file)
	_ = file.SetReadDeadline(time.Time{})
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read the Work service's local screen reply: %w", err)
	}
	if !reply.OK {
		_ = conn.Close()
		return nil, &Error{Code: reply.Code, Message: reply.Error}
	}
	return conn, nil
}

// readReply reads one line byte by byte so no live protocol bytes after it
// are consumed.
func readReply(r io.Reader) (Reply, error) {
	var line []byte
	buffer := make([]byte, 1)
	for len(line) < 4096 {
		if _, err := io.ReadFull(r, buffer); err != nil {
			return Reply{}, err
		}
		if buffer[0] == '\n' {
			var reply Reply
			if err := json.Unmarshal(line, &reply); err != nil {
				return Reply{}, err
			}
			if reply.Version != ProtocolVersion {
				return Reply{}, fmt.Errorf("unsupported local screen protocol version %d", reply.Version)
			}
			return reply, nil
		}
		line = append(line, buffer[0])
	}
	return Reply{}, errors.New("reply line too long")
}

type pipeConn struct {
	file          *os.File
	local, remote net.Addr
	closeOnce     sync.Once
}

func (c *pipeConn) Read(p []byte) (int, error) {
	n, err := c.file.Read(p)
	if err != nil && isPipeEnd(err) {
		err = io.EOF
	}
	return n, err
}

func (c *pipeConn) Write(p []byte) (int, error) { return c.file.Write(p) }
func (c *pipeConn) Close() error {
	var err error
	c.closeOnce.Do(func() { err = c.file.Close() })
	return err
}
func (c *pipeConn) LocalAddr() net.Addr                { return c.local }
func (c *pipeConn) RemoteAddr() net.Addr               { return c.remote }
func (c *pipeConn) SetDeadline(t time.Time) error      { return c.file.SetDeadline(t) }
func (c *pipeConn) SetReadDeadline(t time.Time) error  { return c.file.SetReadDeadline(t) }
func (c *pipeConn) SetWriteDeadline(t time.Time) error { return c.file.SetWriteDeadline(t) }

func isPipeEnd(err error) bool {
	return errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) || errors.Is(err, os.ErrClosed) || strings.Contains(err.Error(), "pipe has been ended")
}

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }
