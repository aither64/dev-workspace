package maintenance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	syncatomic "sync/atomic"
)

// RequireAdmission is a passive execution fence. It never creates a record or
// resumes a native thread. Existing source tools and acknowledgement control use
// their own operation-bound path rather than weakening ordinary admission.
func RequireAdmission(root, profile, workspace string) error {
	if root == "" || profile == "" || workspace == "" {
		return nil
	}
	store := Store{Root: root, Profile: profile}
	if _, e := store.Startup(); e != nil {
		return e
	}
	o, e := store.active(store.admissionStatus)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	if o.Terminal() {
		return nil
	}
	if o.Schema == Schema {
		return errors.New("workspace maintenance is awaiting completion; new work is held")
	}
	for _, s := range o.Services {
		if s.Workspace == workspace {
			return errors.New("workspace maintenance is awaiting completion; new work is held")
		}
	}
	return nil
}

// Keep only the phase of one fully decoded current-schema record. Every
// caller still reads the private pointer and operation, checks identity
// and applies the fence. Historical status stays with its original owner.
var lastPhase syncatomic.Pointer[operationPhase]

type operationPhase struct {
	data               []byte
	id, profile, phase string
}

func (s Store) admissionStatus(id string) (Operation, error) {
	if !uuid.MatchString(id) || !filepath.IsAbs(s.Root) {
		return Operation{}, errors.New("invalid maintenance store identity")
	}
	data, err := privateRead(s.Path(id))
	if err != nil {
		return Operation{}, err
	}
	if item := lastPhase.Load(); item != nil && item.profile == s.Profile && item.id == id && bytes.Equal(item.data, data) {
		return Operation{Schema: Schema, Phase: item.phase}, nil
	}
	identity, err := s.operationIdentity(id, data)
	if err != nil {
		return Operation{}, err
	}
	if identity.Schema != Schema {
		return s.loadStatus(id)
	}
	o, err := s.decodeCurrentOperation(id, data)
	if err != nil {
		return Operation{}, err
	}
	if len(data) <= 1<<20 {
		lastPhase.Store(&operationPhase{data, id, s.Profile, o.Phase})
	}
	return o, nil
}

var errWorkAdmissionHeld = errors.New("maintenance availability could not be verified")

// RequireWorkReadAdmission is a bounded check for optional dashboard links.
// The caller holds transition SH. Older owners and retained records without
// a current pointer require the full admission used by explicit requests.
func RequireWorkReadAdmission(ctx context.Context, root, profile string) error {
	if ctx.Err() != nil || !filepath.IsAbs(root) || !filepath.IsAbs(profile) {
		return errWorkAdmissionHeld
	}
	store := Store{Root: root, Profile: profile}
	dir := store.directory()
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return ctx.Err()
	}
	if err != nil || !info.IsDir() {
		return errWorkAdmissionHeld
	}
	startup := filepath.Join(dir, "startup.json")
	if err := requireRegularWorkRecord(startup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errWorkAdmissionHeld
	}
	state, err := store.Startup()
	if err != nil || state.Pending || ctx.Err() != nil {
		return errWorkAdmissionHeld
	}
	active := filepath.Join(dir, "active.json")
	if err := requireRegularWorkRecord(active); errors.Is(err, os.ErrNotExist) {
		if err := requireEmptyWorkDirectory(dir); err != nil {
			return err
		}
		return ctx.Err()
	} else if err != nil {
		return errWorkAdmissionHeld
	}
	data, err := privateRead(active)
	if err != nil {
		return errWorkAdmissionHeld
	}
	id, err := store.activeOperationID(data)
	if err != nil || !uuid.MatchString(id) || ctx.Err() != nil {
		return errWorkAdmissionHeld
	}
	path := store.Path(id)
	info, err = os.Lstat(filepath.Dir(path))
	if err != nil || !info.IsDir() || requireRegularWorkRecord(path) != nil {
		return errWorkAdmissionHeld
	}
	operation, err := store.Load(id)
	if err != nil || operation.Schema != Schema || !operation.Terminal() {
		return errWorkAdmissionHeld
	}
	return ctx.Err()
}

func requireRegularWorkRecord(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errWorkAdmissionHeld
	}
	return nil
}

func requireEmptyWorkDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return errWorkAdmissionHeld
	}
	defer dir.Close()
	// These are the only ordinary files in a store without operations.
	// An extra entry always holds, so there is no need to read past three.
	entries, err := dir.ReadDir(3)
	if !errors.Is(err, io.EOF) && err != nil || len(entries) > 2 {
		return errWorkAdmissionHeld
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || (entry.Name() != "operation.lock" && entry.Name() != "startup.json") {
			return errWorkAdmissionHeld
		}
	}
	return nil
}

// SuppressActive records Stop intent before the caller waits for outer package
// admission. No native request or package-generation lock belongs in this path.
func SuppressActive(ctx context.Context, root, profile, workspace, thread string) error {
	if root == "" || profile == "" || workspace == "" {
		return nil
	}
	store := Store{Root: root, Profile: profile}
	o, e := store.Active()
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	if o.Terminal() {
		return nil
	}
	matched := -1
	for i, p := range o.Participants {
		if p.Workspace == workspace && p.MatchesThread(thread) {
			if matched >= 0 {
				return errors.New("maintenance stop participant is ambiguous")
			}
			matched = i
		}
	}
	if matched >= 0 {
		if o.Schema != Schema {
			identity := Identity{Schema: o.Schema, OperationID: o.OperationID, Profile: o.Profile, SourcePackage: o.SourcePackage}
			data, err := store.ownerControl(ctx, identity, "suppress-resume", workspace, thread)
			if err != nil {
				return err
			}
			var result struct {
				Schema int    `json:"schema"`
				Status string `json:"status"`
			}
			if DecodeEnvelope(data, &result) != nil || result.Schema != TransportSchema || result.Status != "suppressed" {
				return errors.New("retained owner Stop refused")
			}
			return nil
		}
		_, e = (Controller{Store: store}).SuppressResume(ctx, Request{OperationID: o.OperationID, ThreadID: thread})
		return e
	}
	return nil
}

// Historical status belongs to its immutable SourcePackage. Project only common
// identity and phase/membership; never decode old Finished or deadline semantics.
func (s Store) loadStatus(id string) (Operation, error) {
	identity, err := s.Identity(id)
	if err != nil {
		return Operation{}, err
	}
	if identity.Schema == Schema {
		return s.Load(id)
	}
	data, err := s.ownerControl(context.Background(), identity, "status", "", "")
	if err != nil {
		return Operation{}, err
	}
	var result struct {
		Schema    int    `json:"schema"`
		Status    string `json:"status"`
		Operation *struct {
			Schema        int    `json:"schema"`
			OperationID   string `json:"operationId"`
			Profile       string `json:"profile"`
			SourcePackage string `json:"sourcePackage"`
			Phase         string `json:"phase"`
			Services      []struct {
				Workspace string `json:"workspace"`
			} `json:"services"`
			Participants []struct {
				Workspace string `json:"workspace"`
				Thread    string `json:"thread"`
			} `json:"participants"`
		} `json:"operation"`
	}
	if err = DecodeEnvelope(data, &result); err != nil {
		return Operation{}, err
	}
	o := result.Operation
	if result.Schema != TransportSchema || o == nil || o.Schema != identity.Schema || o.OperationID != identity.OperationID || o.Profile != identity.Profile || o.SourcePackage != identity.SourcePackage || o.Phase == "" || result.Status != o.Phase || o.Services == nil || o.Participants == nil {
		return Operation{}, errors.New("retained owner status identity changed")
	}
	projected := Operation{Schema: o.Schema, OperationID: o.OperationID, Profile: o.Profile, SourcePackage: o.SourcePackage, Phase: o.Phase, Services: []Service{}, Participants: []Participant{}}
	services := map[string]bool{}
	for _, service := range o.Services {
		if !filepath.IsAbs(service.Workspace) || services[service.Workspace] {
			return Operation{}, errors.New("invalid retained owner services")
		}
		services[service.Workspace] = true
		projected.Services = append(projected.Services, Service{Workspace: service.Workspace})
	}
	participants := map[string]bool{}
	for _, p := range o.Participants {
		key := p.Workspace + ":" + p.Thread
		if !services[p.Workspace] || p.Thread == "" || participants[key] {
			return Operation{}, errors.New("invalid retained owner participants")
		}
		participants[key] = true
		projected.Participants = append(projected.Participants, Participant{Workspace: p.Workspace, Thread: p.Thread})
	}
	return projected, nil
}

type ownerOutput struct{ buffer bytes.Buffer }

func (b *ownerOutput) Write(p []byte) (int, error) {
	if b.buffer.Len()+len(p) > MaxBytes {
		return 0, errors.New("retained owner output exceeds bound")
	}
	return b.buffer.Write(p)
}
func (s Store) ownerControl(ctx context.Context, identity Identity, action, workspace, thread string) ([]byte, error) {
	owner, err := filepath.EvalSymlinks(identity.SourcePackage)
	if err != nil || owner != identity.SourcePackage {
		return nil, errors.New("retained maintenance owner unavailable")
	}
	executable := filepath.Join(owner, "bin/workspace-portal")
	info, err := os.Stat(executable)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return nil, errors.New("retained maintenance owner unavailable")
	}
	if workspace == "" {
		workspace = s.Root
	}
	request, _ := json.Marshal(Request{Schema: TransportSchema, Action: action, OperationID: identity.OperationID, ThreadID: thread})
	command := exec.CommandContext(ctx, executable, "maintenance-control", "--user-state-root", s.Root, "--host-profile", s.Profile, "--workspace", workspace)
	command.Stdin = bytes.NewReader(request)
	var output ownerOutput
	command.Stdout = &output
	if err = command.Run(); err != nil {
		return nil, err
	}
	return output.buffer.Bytes(), nil
}
