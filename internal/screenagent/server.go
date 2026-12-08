package screenagent

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// MCP protocol versions this server speaks, newest first.
var mcpVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// Tool is one action that MCP and JSON-lines clients may call by name.
type Tool struct {
	Name        string
	Title       string
	Description string
	// InputSchema is the JSON Schema of the arguments object.
	InputSchema map[string]any
	// Annotations are MCP tool hints such as readOnlyHint and
	// destructiveHint.
	Annotations map[string]any
	Run         func(ctx context.Context, args Args) (Result, error)
}

// Server serves a tool set over the Model Context Protocol or JSON lines.
type Server struct {
	Name         string
	Title        string
	Version      string
	Instructions string
	Tools        []Tool
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolDefinition struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// Schema returns a JSON Schema object with the given properties that rejects
// unknown properties.
func Schema(properties map[string]any, required ...string) map[string]any {
	out := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

// Hints returns MCP tool annotations. openWorld marks tools that reach
// another computer or a network service.
func Hints(readOnly, destructive, idempotent, openWorld bool) map[string]any {
	hints := map[string]any{"readOnlyHint": readOnly, "openWorldHint": openWorld}
	if !readOnly {
		hints["destructiveHint"] = destructive
		hints["idempotentHint"] = idempotent
	}
	return hints
}

func (s *Server) definitions() []toolDefinition {
	out := make([]toolDefinition, 0, len(s.Tools))
	for _, tool := range s.Tools {
		out = append(out, toolDefinition{Name: tool.Name, Title: tool.Title, Description: tool.Description, InputSchema: tool.InputSchema, Annotations: tool.Annotations})
	}
	return out
}

func (s *Server) tool(name string) (Tool, bool) {
	for _, tool := range s.Tools {
		if tool.Name == name {
			return tool, true
		}
	}
	return Tool{}, false
}

// Call runs one tool by name.
func (s *Server) Call(ctx context.Context, name string, args Args) (Result, error) {
	tool, ok := s.tool(name)
	if !ok {
		return Result{}, fail("bad_request", "unknown action %q", name)
	}
	if args == nil {
		args = Args{}
	}
	return tool.Run(ctx, args)
}

// ServeMCP runs a Model Context Protocol server over newline-delimited
// JSON-RPC on r and w until r ends. Tool calls run one at a time in arrival
// order; pings and lists answer at once.
func (s *Server) ServeMCP(ctx context.Context, r io.Reader, w io.Writer) error {
	var writeMu sync.Mutex
	write := func(message rpcMessage) {
		message.JSONRPC = "2.0"
		data, err := json.Marshal(message)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_, _ = w.Write(append(data, '\n'))
	}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 64<<20)
	var calls sync.WaitGroup
	defer calls.Wait()
	actions := make(chan func(), 64)
	go func() {
		for action := range actions {
			action()
		}
	}()
	defer close(actions)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var request rpcMessage
		if err := json.Unmarshal(line, &request); err != nil {
			write(rpcMessage{ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error"}})
			continue
		}
		if request.Method == "" {
			continue // a response to a request we never send
		}
		notification := len(request.ID) == 0
		switch request.Method {
		case "initialize":
			var params struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(request.Params, &params)
			chosen := mcpVersions[0]
			for _, supported := range mcpVersions {
				if params.ProtocolVersion == supported {
					chosen = supported
				}
			}
			write(rpcMessage{ID: request.ID, Result: map[string]any{
				"protocolVersion": chosen,
				"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
				"serverInfo":      map[string]any{"name": s.Name, "title": s.Title, "version": s.Version},
				"instructions":    s.Instructions,
			}})
		case "ping":
			if !notification {
				write(rpcMessage{ID: request.ID, Result: map[string]any{}})
			}
		case "tools/list":
			write(rpcMessage{ID: request.ID, Result: map[string]any{"tools": s.definitions()}})
		case "tools/call":
			var params struct {
				Name      string `json:"name"`
				Arguments Args   `json:"arguments"`
			}
			if err := json.Unmarshal(request.Params, &params); err != nil || params.Name == "" {
				write(rpcMessage{ID: request.ID, Error: &rpcError{Code: -32602, Message: "tools/call needs a tool name"}})
				continue
			}
			tool, known := s.tool(params.Name)
			if !known {
				write(rpcMessage{ID: request.ID, Error: &rpcError{Code: -32602, Message: fmt.Sprintf("unknown tool %q", params.Name)}})
				continue
			}
			if params.Arguments == nil {
				params.Arguments = Args{}
			}
			id := request.ID
			calls.Add(1)
			actions <- func() {
				defer calls.Done()
				result, err := tool.Run(ctx, params.Arguments)
				write(rpcMessage{ID: id, Result: toolResult(result, err)})
			}
		default:
			if !notification {
				write(rpcMessage{ID: request.ID, Error: &rpcError{Code: -32601, Message: "method not found: " + request.Method}})
			}
		}
	}
	return scanner.Err()
}

func toolResult(result Result, err error) map[string]any {
	if err != nil {
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": "Error " + err.Error()}},
			"isError": true,
		}
	}
	content := []map[string]any{}
	if result.PNG != nil {
		content = append(content, map[string]any{"type": "image", "data": base64.StdEncoding.EncodeToString(result.PNG), "mimeType": "image/png"})
	}
	if result.Text != "" {
		content = append(content, map[string]any{"type": "text", "text": result.Text})
	}
	out := map[string]any{"content": content, "isError": false}
	if result.Data != nil {
		// MCP requires structured content to be a JSON object.
		if object, ok := asObject(result.Data); ok {
			out["structuredContent"] = object
		}
	}
	return out
}

func asObject(value any) (map[string]any, bool) {
	if object, ok := value.(map[string]any); ok {
		return object, true
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	var object map[string]any
	if json.Unmarshal(data, &object) != nil || object == nil {
		return nil, false
	}
	return object, true
}

// ServeJSONLines runs tools from newline-delimited JSON requests such as
// {"id":1,"action":"left_click","coordinate":[100,200]} and writes one JSON
// response per request: {"id":1,"ok":true,"text":"...","image_png":"<base64>"}.
// Every tool the MCP server lists is available as an action.
func (s *Server) ServeJSONLines(ctx context.Context, r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 64<<20)
	encoder := json.NewEncoder(w)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var args Args
		response := map[string]any{}
		if err := json.Unmarshal(line, &args); err != nil {
			response["ok"] = false
			response["error"] = "bad_request: invalid JSON"
			_ = encoder.Encode(response)
			continue
		}
		if id, ok := args["id"]; ok {
			response["id"] = id
			delete(args, "id")
		}
		action, _ := args.str("action")
		delete(args, "action")
		if action == "" {
			response["ok"] = false
			response["error"] = "bad_request: missing action"
			_ = encoder.Encode(response)
			continue
		}
		result, err := s.Call(ctx, action, args)
		if err != nil {
			response["ok"] = false
			response["error"] = err.Error()
			response["code"] = Code(err)
		} else {
			response["ok"] = true
			response["text"] = result.Text
			if result.PNG != nil {
				response["image_png"] = base64.StdEncoding.EncodeToString(result.PNG)
			}
			if result.Data != nil {
				response["data"] = result.Data
			}
		}
		if err := encoder.Encode(response); err != nil {
			return err
		}
	}
	return scanner.Err()
}
