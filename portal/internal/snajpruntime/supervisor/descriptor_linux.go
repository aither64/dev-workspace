//go:build linux

// Package supervisor implements the passive startup boundary for a managed
// snajpagent systemd invocation.
package supervisor

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

var ErrIdentity = errors.New("snajpagent supervisor launch identity mismatch")

const descriptorLimit = 65536

var (
	idPattern         = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	digestPattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	invocationPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	slugPattern       = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}-[a-z0-9][a-z0-9-]*$`)
	storePattern      = regexp.MustCompile(`^/nix/store/[a-z0-9]{32}-[^/]+$`)
)

// Descriptor contains the fixed schema-1 data published by the host. The
// digest is external to this structure and covers the original byte snapshot.
type Descriptor struct {
	Schema            int    `json:"schema"`
	Workspace         string `json:"workspace"`
	Slug              string `json:"slug"`
	Incarnation       string `json:"session_incarnation"`
	BindingRevision   uint64 `json:"binding_revision"`
	InstanceID        string `json:"instance_id"`
	RequestID         string `json:"request_id"`
	AppStorePath      string `json:"app_store_path"`
	ReplacesRequestID string `json:"replaces_request_id,omitempty"`
}

// Launch identifies the descriptor snapshot and instance directory passed by
// the unprivileged host bootstrap. InvocationID comes from systemd.
type Launch struct {
	LaunchRequest     string
	CredentialsDir    string
	InstanceDirectory string
	InstanceID        string
	RequestID         string
	Digest            string
	InvocationID      string
	AuthDirectory     string
	// Team is injected by the exact installed command composition. It is
	// absent for older packages and fixtures that only admit the lead.
	Team *TeamAuthority
}

func (l Launch) validate() error {
	if !idPattern.MatchString(l.InstanceID) || !idPattern.MatchString(l.RequestID) ||
		!digestPattern.MatchString(l.Digest) || !invocationPattern.MatchString(l.InvocationID) ||
		strings.Trim(l.InvocationID, "0") == "" {
		return ErrIdentity
	}
	if l.AuthDirectory != "" && (!validPath(l.AuthDirectory) || filepath.Base(l.AuthDirectory) != "auth" ||
		filepath.Base(filepath.Dir(l.AuthDirectory)) != "dotdir") {
		return fmt.Errorf("%w: invalid managed auth directory", ErrIdentity)
	}
	if !validPath(l.CredentialsDir) || l.LaunchRequest != filepath.Join(l.CredentialsDir, "launch.json") {
		return fmt.Errorf("%w: launch request must be the credential snapshot", ErrIdentity)
	}
	if !validPath(l.InstanceDirectory) || filepath.Base(l.InstanceDirectory) != l.InstanceID ||
		filepath.Base(filepath.Dir(l.InstanceDirectory)) != "instances" {
		return fmt.Errorf("%w: invalid instance directory", ErrIdentity)
	}
	return nil
}

// ReadDescriptor opens the exact verified host credential snapshot. This
// gives the installed Team installer the same descriptor as Run.
func (l Launch) ReadDescriptor() (Descriptor, error) {
	if err := l.validate(); err != nil {
		return Descriptor{}, err
	}
	return l.readDescriptor()
}

func (l Launch) readDescriptor() (Descriptor, error) {
	file, err := os.OpenFile(l.LaunchRequest, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Descriptor{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Descriptor{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > descriptorLimit {
		return Descriptor{}, fmt.Errorf("%w: invalid launch snapshot file", ErrIdentity)
	}
	data, err := io.ReadAll(io.LimitReader(file, descriptorLimit+1))
	if err != nil {
		return Descriptor{}, err
	}
	if len(data) > descriptorLimit {
		return Descriptor{}, fmt.Errorf("%w: oversized launch snapshot", ErrIdentity)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != l.Digest {
		return Descriptor{}, fmt.Errorf("%w: descriptor digest differs", ErrIdentity)
	}
	descriptor, err := decodeDescriptor(data)
	if err != nil {
		return Descriptor{}, err
	}
	if descriptor.InstanceID != l.InstanceID || descriptor.RequestID != l.RequestID {
		return Descriptor{}, fmt.Errorf("%w: descriptor instance or request differs", ErrIdentity)
	}
	return descriptor, nil
}

// Decode the flat host object with exact keys. encoding/json's struct key
// matching allows case aliases and duplicate keys, which are unsuitable here.
func decodeDescriptor(data []byte) (Descriptor, error) {
	var descriptor Descriptor
	if !utf8.Valid(data) {
		return descriptor, fmt.Errorf("%w: invalid launch snapshot text", ErrIdentity)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return descriptor, fmt.Errorf("%w: expected launch descriptor object", ErrIdentity)
	}
	fields := map[string]any{
		"schema": &descriptor.Schema, "workspace": &descriptor.Workspace, "slug": &descriptor.Slug,
		"session_incarnation": &descriptor.Incarnation, "binding_revision": &descriptor.BindingRevision,
		"instance_id": &descriptor.InstanceID, "request_id": &descriptor.RequestID,
		"app_store_path": &descriptor.AppStorePath, "replaces_request_id": &descriptor.ReplacesRequestID,
	}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		field, found := fields[key]
		if err != nil || !ok || !found {
			return Descriptor{}, fmt.Errorf("%w: unsupported or repeated launch descriptor field", ErrIdentity)
		}
		delete(fields, key)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil || bytes.Equal(value, []byte("null")) || json.Unmarshal(value, field) != nil {
			return Descriptor{}, fmt.Errorf("%w: invalid launch descriptor value", ErrIdentity)
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return Descriptor{}, fmt.Errorf("%w: incomplete launch descriptor", ErrIdentity)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Descriptor{}, fmt.Errorf("%w: trailing launch data", ErrIdentity)
	}
	if descriptor.Schema != 1 || descriptor.BindingRevision == 0 || !validPath(descriptor.Workspace) ||
		!slugPattern.MatchString(descriptor.Slug) || len(descriptor.Slug) > 4096 ||
		!digestPattern.MatchString(descriptor.Incarnation) || !idPattern.MatchString(descriptor.InstanceID) ||
		!idPattern.MatchString(descriptor.RequestID) || !storePattern.MatchString(descriptor.AppStorePath) ||
		!validPath(descriptor.AppStorePath) {
		return Descriptor{}, fmt.Errorf("%w: invalid launch descriptor identity", ErrIdentity)
	}
	if _, missing := fields["replaces_request_id"]; !missing &&
		(!idPattern.MatchString(descriptor.ReplacesRequestID) || descriptor.ReplacesRequestID == descriptor.RequestID) {
		return Descriptor{}, fmt.Errorf("%w: invalid predecessor request", ErrIdentity)
	}
	return descriptor, nil
}

func validPath(path string) bool {
	return len(path) <= 4096 && filepath.IsAbs(path) && filepath.Clean(path) == path && utf8.ValidString(path) &&
		!strings.ContainsFunc(path, unicode.IsControl)
}

func canonicalDirectory(path string) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if resolved != path {
		return fmt.Errorf("%w: directory is not canonical", ErrIdentity)
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: expected a directory", ErrIdentity)
	}
	return nil
}

func verifyAppExecutable(appRoot string) error {
	if err := canonicalDirectory(appRoot); err != nil {
		return err
	}
	expected := filepath.Join(appRoot, "bin", "workspace-portal")
	exe, err := os.Readlink("/proc/self/exe")
	if err != nil {
		return err
	}
	if exe != expected {
		return fmt.Errorf("%w: supervisor executable differs from the admitted app", ErrIdentity)
	}
	return nil
}
