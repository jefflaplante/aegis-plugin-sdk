package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

// Main serves one request: args are what follows the plugin's protocol
// command (`manifest`, `call <tool>` or `view <name>`), stdin carries the
// request and the one JSON document of the answer is written to stdout.
//
// An error is a protocol failure: print it on stderr and exit non-zero.
// A tool or a view that fails for a reason the caller can fix has already
// been answered on stdout, and Main returns nil.
func (p *Plugin) Main(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("which verb: manifest, call <tool> or view <name>")
	}
	switch verb := args[0]; verb {
	case "manifest":
		if len(args) != 1 {
			return errors.New("manifest takes no argument")
		}
		if p.Check != nil {
			if err := p.Check(); err != nil {
				return err
			}
		}
		return writeJSON(stdout, p.Manifest())
	case "call":
		if len(args) != 2 {
			return errors.New("call needs one tool name")
		}
		return p.mainCall(args[1], stdin, stdout)
	case "view":
		if len(args) != 2 {
			return errors.New("view needs one view name")
		}
		return p.mainView(args[1], stdin, stdout)
	default:
		return fmt.Errorf("unknown verb %q (manifest, call, view)", verb)
	}
}

func (p *Plugin) mainCall(tool string, stdin io.Reader, stdout io.Writer) error {
	data, err := readRequest(stdin)
	if err != nil {
		return err
	}
	var req protocol.CallRequest
	if len(data) > 0 {
		if err := json.Unmarshal(data, &req); err != nil {
			return fmt.Errorf("parsing request: %w", err)
		}
	}
	if err := checkProtocol(req.Protocol); err != nil {
		return err
	}
	if req.Tool != "" && req.Tool != tool {
		return fmt.Errorf("request names tool %q but the command names %q", req.Tool, tool)
	}
	// The paths report opens and creates nothing, so it also answers when
	// the store cannot be opened.
	if tool != PathsTool || p.Paths == nil {
		done, err := p.open()
		if err != nil {
			return err
		}
		defer done()
	}
	res, err := p.CallWith(tool, req.Args, req.Context, req.Peers)
	if err != nil {
		return err
	}
	return writeJSON(stdout, res)
}

func (p *Plugin) mainView(name string, stdin io.Reader, stdout io.Writer) error {
	req := protocol.ViewRequest{}
	if terminal(stdin) {
		// Run by hand: the view is drawn in full.
		req.Supports = AllCapabilities
	} else {
		data, err := readRequest(stdin)
		if err != nil {
			return err
		}
		// An empty stdin is a gateway from before the request existed.
		if len(data) > 0 {
			if err := json.Unmarshal(data, &req); err != nil {
				return fmt.Errorf("parsing request: %w", err)
			}
		}
	}
	if err := checkProtocol(req.Protocol); err != nil {
		return err
	}
	if req.View != "" && req.View != name {
		return fmt.Errorf("request names view %q but the command names %q", req.View, name)
	}
	req.View = name
	if p.view(name) != nil {
		done, err := p.open()
		if err != nil {
			return err
		}
		defer done()
	}
	res, err := p.View(req)
	if err != nil {
		return err
	}
	return writeJSON(stdout, res)
}

func (p *Plugin) open() (func(), error) {
	if p.Open == nil {
		return func() {}, nil
	}
	done, err := p.Open()
	if err != nil {
		return nil, err
	}
	if done == nil {
		done = func() {}
	}
	return done, nil
}

func checkProtocol(v int) error {
	if v != 0 && v != protocol.Version {
		return fmt.Errorf("protocol %d is not supported (this plugin speaks %d)", v, protocol.Version)
	}
	return nil
}

// terminal reports whether r is a person's terminal, which has no request
// to read.
func terminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	// /dev/null is a character device too, and is an empty request.
	if null, err := os.Stat(os.DevNull); err == nil && os.SameFile(info, null) {
		return false
	}
	return true
}

// readRequest reads the request, bounded, and returns nil for none.
func readRequest(r io.Reader) ([]byte, error) {
	if r == nil || terminal(r) {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(r, protocol.MaxRequestBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading request: %w", err)
	}
	if len(data) > protocol.MaxRequestBytes {
		return nil, fmt.Errorf("request is larger than %d bytes", protocol.MaxRequestBytes)
	}
	return bytes.TrimSpace(data), nil
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}
