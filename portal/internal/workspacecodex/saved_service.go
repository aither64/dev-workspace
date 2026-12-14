package workspacecodex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"golang.org/x/sys/unix"
)

// Private, one proof per connection. A restarted reader cannot finish an
// earlier reader's proof. Native fallback reads stay in the original observer.
type savedRequest struct {
	Version                                int
	Workspace, Home, Socket, Package, Slug string
}
type savedReply struct {
	State    string
	Fallback map[string]string
}

func (c *Client) savedRequest(slug string) savedRequest {
	return savedRequest{1, c.workspace, c.CodexHome, c.socket, c.PackageRoot, slug}
}

func (c *Client) savedSocket() string {
	return filepath.Join(filepath.Dir(c.socket), "saved-scope.sock")
}

func (c *Client) ServeSavedIndex() error {
	path := c.savedSocket()
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 || !ownedSavedInfo(info) {
			return errSavedCoverage
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	idx, err := openSavedIndex(c.CodexHome)
	if err != nil {
		return err
	}
	defer unix.Close(idx.fd)
	listener, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	go func() { _ = idx.collect(); listener.Close() }()
	slots := make(chan struct{}, 32)
	for {
		conn, err := listener.Accept()
		if err != nil {
			return errSavedCoverage
		}
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				if errors.Is(c.serveScope(conn, idx), errSavedCoverage) {
					listener.Close()
				}
			}()
		default:
			conn.Close()
		}
	}
}

func (c *Client) serveScope(conn net.Conn, idx *savedIndex) error {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(4 * time.Minute))
	in := json.NewDecoder(io.LimitReader(conn, 32<<10))
	out := json.NewEncoder(conn)
	var request savedRequest
	if err := in.Decode(&request); err != nil || !session.ValidSlug(request.Slug) || request != c.savedRequest(request.Slug) {
		return errors.New("invalid scope request")
	}
	proof := &savedProof{cwd: filepath.Join(c.workspace, "work", request.Slug)}
	defer idx.release(proof)
	for pass := 0; pass < 2; pass++ {
		if pass != 0 {
			var finish bool
			if err := in.Decode(&finish); err != nil || !finish {
				return errors.New("scope read interrupted")
			}
		}
		fallback, err := idx.sample(proof)
		if err != nil {
			var cause *ObservationError
			if errors.As(err, &cause) && cause.Code == "conversation_residue" {
				return out.Encode(savedReply{State: "conflict"})
			}
			if errors.As(err, &cause) && cause.Code == "saved_inventory_changed" {
				return out.Encode(savedReply{State: "changed"})
			}
			if !errors.Is(err, errSavedCoverage) {
				return out.Encode(savedReply{State: "unknown"})
			}
			return err
		}
		if err := out.Encode(savedReply{State: "clear", Fallback: fallback}); err != nil {
			return err
		}
	}
	return nil
}

// The deployed reader never silently switches to the full scan on failure.
// Callers still bracket the native and submission checks with fresh samples.
func (c *Client) withSavedScope(ctx context.Context, cwd string, check func() error) error {
	slug := filepath.Base(cwd)
	if !session.ValidSlug(slug) || cwd != filepath.Join(c.workspace, "work", slug) {
		return errSavedCoverage
	}
	unavailable := func() error {
		return observationFailure("saved_reader_unavailable", "The saved conversation reader is unavailable. Retry after it reconciles.")
	}
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", c.savedSocket())
	if err != nil {
		return unavailable()
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	send := json.NewEncoder(conn)
	receive := json.NewDecoder(io.LimitReader(conn, 8<<20))
	read := func(payload any) (map[string]string, error) {
		conn.SetDeadline(time.Now().Add(20 * time.Second))
		var reply savedReply
		if send.Encode(payload) != nil || receive.Decode(&reply) != nil {
			return nil, unavailable()
		}
		switch reply.State {
		case "clear":
			if reply.Fallback != nil {
				return reply.Fallback, nil
			}
		case "conflict":
			return nil, savedConflict()
		case "changed":
			return nil, savedInventoryChanged()
		case "unknown":
			return nil, observationFailure("absence_unavailable", "Saved conversation scope cannot be verified.")
		}
		return nil, unavailable()
	}
	first, err := read(c.savedRequest(slug))
	if err != nil {
		return err
	}
	budget := savedScopes{metadataRemaining: time.Minute}
	metadata := make(map[string]codex.ThreadMetadata, len(first))
	for pass := 0; pass < 2; pass++ {
		for path, id := range first {
			item, err := budget.resolveSavedFile(ctx, c, path, id)
			if err != nil {
				return observationFailure("absence_unavailable", "Saved metadata cannot be verified.")
			}
			if item.Cwd == cwd {
				return savedConflict()
			}
			if pass != 0 && !reflect.DeepEqual(metadata[path], item) {
				return savedInventoryChanged()
			}
			metadata[path] = item
		}
		if pass == 0 {
			if err := check(); err != nil {
				return err
			}
		}
	}
	last, err := read(true)
	if err != nil {
		return err
	}
	if !maps.Equal(first, last) {
		return savedInventoryChanged()
	}
	return nil
}
