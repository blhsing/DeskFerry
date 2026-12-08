//go:build windows

package screenview

import (
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"deskferry/internal/clipdata"
	"deskferry/internal/winclip"
)

// UserClipboardHelperArg starts DeskFerry.exe as the signed-in user's
// clipboard process (RunUserClipboardHelper).
const UserClipboardHelperArg = "-clipboard-user-helper"

// The screen helper runs as LocalSystem so it can show and control the sign-in
// and UAC screens, but Windows gives LocalSystem an empty copy of what many
// programs put on the clipboard (Explorer and others render it only on
// request, for the user who copied). So while it runs as LocalSystem the
// helper reads and writes the clipboard through a small process that runs as
// the signed-in user in the same session, and opens copied files through it
// too (the user's mapped drives are not LocalSystem's). If that process
// cannot run, the helper uses the clipboard itself.

type userClipRequest struct {
	Op       string // read, write, open, close
	Data     *clipdata.Data
	FilesDir string
	Path     string
	Handle   uint64
}

type userClipResponse struct {
	Data   *clipdata.Data
	Handle uint64
	Err    string
}

// userClipboardOps is the clipboard the user's process serves.
type userClipboardOps struct {
	read  func() (*clipdata.Data, error)
	write func(*clipdata.Data, string) error
}

// RunUserClipboardHelper serves clipboard requests from the screen helper on
// standard input and output until the helper closes its input.
func RunUserClipboardHelper() error {
	return serveUserClipboard(os.Stdin, os.Stdout, userClipboardOps{read: winclip.Read, write: winclip.Write})
}

func serveUserClipboard(r io.Reader, w io.Writer, ops userClipboardOps) error {
	dec := gob.NewDecoder(r)
	enc := gob.NewEncoder(w)
	open := map[uint64]windows.Handle{}
	defer func() {
		for _, h := range open {
			windows.CloseHandle(h)
		}
	}()
	for {
		var req userClipRequest
		if err := dec.Decode(&req); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		var resp userClipResponse
		var err error
		switch req.Op {
		case "read":
			resp.Data, err = ops.read()
		case "write":
			if req.Data == nil {
				req.Data = &clipdata.Data{}
			}
			err = ops.write(req.Data, req.FilesDir)
		case "open":
			var h windows.Handle
			h, err = openForRead(req.Path)
			if err == nil {
				open[uint64(h)] = h
				resp.Handle = uint64(h)
			}
		case "close":
			if h, ok := open[req.Handle]; ok {
				windows.CloseHandle(h)
				delete(open, req.Handle)
			}
		default:
			err = fmt.Errorf("unknown clipboard request %q", req.Op)
		}
		if err != nil {
			resp.Err = err.Error()
		}
		if err := enc.Encode(&resp); err != nil {
			return err
		}
	}
}

func openForRead(path string) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
}

// userClipboardClient talks to the user's clipboard process.
type userClipboardClient struct {
	mu      sync.Mutex
	enc     *gob.Encoder
	dec     *gob.Decoder
	process windows.Handle // the user's process, for its open file handles
	closer  func()
	dead    bool
}

func (c *userClipboardClient) call(req userClipRequest) (userClipResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var resp userClipResponse
	if c.dead {
		return resp, errors.New("the user's clipboard process has ended")
	}
	if err := c.enc.Encode(&req); err != nil {
		c.fail()
		return resp, fmt.Errorf("ask the user's clipboard process: %w", err)
	}
	if err := c.dec.Decode(&resp); err != nil {
		c.fail()
		return resp, fmt.Errorf("hear from the user's clipboard process: %w", err)
	}
	if resp.Err != "" {
		return resp, errors.New(resp.Err)
	}
	return resp, nil
}

func (c *userClipboardClient) fail() {
	c.dead = true
	if c.closer != nil {
		c.closer()
	}
}

func (c *userClipboardClient) alive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.dead
}

func (c *userClipboardClient) read() (*clipdata.Data, error) {
	resp, err := c.call(userClipRequest{Op: "read"})
	if err != nil {
		return nil, err
	}
	if resp.Data != nil {
		for i := range resp.Data.Files {
			file := &resp.Data.Files[i]
			if file.Source != "" {
				path := file.Source
				file.OpenSource = func() (io.ReadCloser, error) { return c.open(path) }
			}
		}
	}
	return resp.Data, nil
}

func (c *userClipboardClient) write(data *clipdata.Data, filesDir string) error {
	_, err := c.call(userClipRequest{Op: "write", Data: data, FilesDir: filesDir})
	return err
}

// open opens a copied file as the user: the user's process opens it and this
// process takes a copy of its handle.
func (c *userClipboardClient) open(path string) (io.ReadCloser, error) {
	resp, err := c.call(userClipRequest{Op: "open", Path: path})
	if err != nil {
		if file, openErr := os.Open(path); openErr == nil {
			return file, nil
		}
		return nil, err
	}
	var dup windows.Handle
	dupErr := windows.DuplicateHandle(c.process, windows.Handle(resp.Handle), windows.CurrentProcess(), &dup, 0, false, windows.DUPLICATE_SAME_ACCESS)
	_, _ = c.call(userClipRequest{Op: "close", Handle: resp.Handle})
	if dupErr != nil {
		return nil, fmt.Errorf("take %s from the user's clipboard process: %w", path, dupErr)
	}
	return os.NewFile(uintptr(dup), path), nil
}

// sessionUserClipboard starts the user's clipboard process when this process
// runs as LocalSystem, and again if it ends; between failed starts it waits.
type sessionUserClipboard struct {
	mu         sync.Mutex
	client     *userClipboardClient
	retryAfter time.Time
}

func (s *sessionUserClipboard) get() *userClipboardClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil && s.client.alive() {
		return s.client
	}
	s.client = nil
	if time.Now().Before(s.retryAfter) {
		return nil
	}
	client, err := startUserClipboardProcess()
	if err != nil {
		log.Printf("clipboard sync: using the clipboard as LocalSystem; the user's clipboard process could not start: %v", err)
		s.retryAfter = time.Now().Add(10 * time.Second)
		return nil
	}
	s.client = client
	return client
}

func runningAsLocalSystem() bool {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && user.User.Sid.IsWellKnown(windows.WinLocalSystemSid)
}

func startUserClipboardProcess() (*userClipboardClient, error) {
	var sessionID uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &sessionID); err != nil {
		return nil, fmt.Errorf("find this session: %w", err)
	}
	var token windows.Token
	if err := windows.WTSQueryUserToken(sessionID, &token); err != nil {
		return nil, fmt.Errorf("find the signed-in user of session %d: %w", sessionID, err)
	}
	defer token.Close()
	env, err := userEnvironment(token)
	if err != nil {
		return nil, fmt.Errorf("the user's environment: %w", err)
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(executable, UserClipboardHelperArg)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token), HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start it as the user: %w", err)
	}
	process, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("open it: %w", err)
	}
	var once sync.Once
	client := &userClipboardClient{
		enc: gob.NewEncoder(stdin), dec: gob.NewDecoder(stdout), process: process,
		closer: func() {
			once.Do(func() {
				_ = stdin.Close()
				_ = cmd.Process.Kill()
				go func() { _ = cmd.Wait(); windows.CloseHandle(process) }()
			})
		},
	}
	log.Printf("clipboard sync: reading and writing the clipboard as the signed-in user (process %d)", cmd.Process.Pid)
	return client, nil
}

// userEnvironment is the user's own environment block as a list.
func userEnvironment(token windows.Token) ([]string, error) {
	var block *uint16
	if err := windows.CreateEnvironmentBlock(&block, token, false); err != nil {
		return nil, err
	}
	defer windows.DestroyEnvironmentBlock(block)
	var env []string
	for p := block; *p != 0; {
		entry := windows.UTF16PtrToString(p)
		env = append(env, entry)
		p = (*uint16)(unsafe.Add(unsafe.Pointer(p), (len(windows.StringToUTF16(entry)))*2))
	}
	return env, nil
}
