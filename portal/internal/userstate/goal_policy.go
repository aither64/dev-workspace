package userstate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
	"gopkg.in/yaml.v3"
)

var ErrGoalPolicyUnavailable = errors.New("automatic goal policy is unavailable")
var ErrGoalPolicyPending = errors.New("automatic goal policy activation is pending")

// GoalPolicyScope binds the preference to one retained session and its exact
// current native lead. Neither a fork nor a replacement lead inherits consent.
type GoalPolicyScope struct {
	Workspace string `json:"workspace"`
	Slug      string `json:"slug"`
	Root      string `json:"root"`
	Thread    string `json:"thread"`
}

// GoalPolicy is only a preference. Native Codex owns objectives and accounting.
// Pending means Enabled is a requested value, never an effective permission.
type GoalPolicy struct {
	Schema  int             `json:"schema"`
	Scope   GoalPolicyScope `json:"scope"`
	Enabled bool            `json:"enabled"`
	Pending bool            `json:"pending"`
}

type GoalPolicyStore struct{ Root, Workspace string }

func (s GoalPolicyStore) validScope(scope GoalPolicyScope) bool {
	return filepath.IsAbs(s.Root) && filepath.IsAbs(s.Workspace) && scope.Workspace == s.Workspace &&
		scope.Slug != "" && scope.Slug != "." && scope.Slug != ".." && len(scope.Slug) <= 256 &&
		!strings.ContainsAny(scope.Slug, "/\\\x00") && scope.Root != "" && scope.Thread != "" &&
		len(scope.Root) <= 128 && len(scope.Thread) <= 128
}

func (s GoalPolicyStore) path(scope GoalPolicyScope) string {
	key := sha256.Sum256([]byte(scope.Root))
	return filepath.Join(WorkspaceDirectory(s.Root, "goal-policy", s.Workspace), scope.Slug, hex.EncodeToString(key[:])+".json")
}

// Load is passive. Absence is an explicit default-off result and creates nothing.
func (s GoalPolicyStore) Load(scope GoalPolicyScope) (GoalPolicy, error) {
	if !s.validScope(scope) {
		return GoalPolicy{}, ErrGoalPolicyUnavailable
	}
	file, err := os.Open(s.path(scope))
	if errors.Is(err, os.ErrNotExist) {
		// Schema zero is an in-memory absence sentinel, never a saved format.
		return GoalPolicy{Scope: scope}, nil
	}
	if err != nil {
		return GoalPolicy{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	var owner unix.Stat_t
	if err != nil || unix.Fstat(int(file.Fd()), &owner) != nil || !info.Mode().IsRegular() ||
		info.Mode().Perm() != 0600 || owner.Uid != uint32(os.Geteuid()) || info.Size() > 4096 {
		return GoalPolicy{}, ErrGoalPolicyUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(data) > 4096 {
		return GoalPolicy{}, ErrGoalPolicyUnavailable
	}
	// The YAML decoder detects duplicate keys, including within the scope; the
	// JSON decoder below still requires JSON and rejects unknown fields.
	var keys map[string]any
	if yaml.Unmarshal(data, &keys) != nil {
		return GoalPolicy{}, ErrGoalPolicyUnavailable
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || !goalPolicyBoolean(fields["enabled"]) || !goalPolicyBoolean(fields["pending"]) {
		return GoalPolicy{}, ErrGoalPolicyUnavailable
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var policy GoalPolicy
	if decoder.Decode(&policy) != nil || decoder.Decode(new(any)) != io.EOF || policy.Schema != 1 || policy.Scope != scope {
		return GoalPolicy{}, ErrGoalPolicyUnavailable
	}
	return policy, nil
}

func goalPolicyBoolean(raw json.RawMessage) bool {
	return string(raw) == "true" || string(raw) == "false"
}

// Save is a short atomic checkpoint. Its caller owns the session runtime EX
// fence across activation and revalidates the scope before each checkpoint.
// It makes no native call and never records a goal mutation outcome.
func (s GoalPolicyStore) Save(policy GoalPolicy) error {
	if policy.Schema != 1 || !s.validScope(policy.Scope) {
		return ErrGoalPolicyUnavailable
	}
	path := s.path(policy.Scope)
	for _, directory := range []string{filepath.Join(s.Root, "goal-policy"), WorkspaceDirectory(s.Root, "goal-policy", s.Workspace), filepath.Dir(path)} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			return err
		}
		info, err := os.Stat(directory)
		var owner unix.Stat_t
		if err != nil || unix.Stat(directory, &owner) != nil || !info.IsDir() ||
			info.Mode().Perm() != 0700 || owner.Uid != uint32(os.Geteuid()) {
			return ErrGoalPolicyUnavailable
		}
	}
	data, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".goal-policy-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(append(data, '\n')); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// Absent is a passive fast path for predecessor sessions. Presence always
// requires full exact-scope decoding; it never treats a foreign record as off.
func (s GoalPolicyStore) Absent(slug, root string) (bool, error) {
	scope := GoalPolicyScope{Workspace: s.Workspace, Slug: slug, Root: root, Thread: "probe"}
	if !s.validScope(scope) {
		return false, ErrGoalPolicyUnavailable
	}
	_, err := os.Lstat(s.path(scope))
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	return false, err
}
