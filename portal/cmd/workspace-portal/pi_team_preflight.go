package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
	"github.com/aither64/dev-workspace/portal/internal/progressobserver"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/web"
)

const piTeamOutputLimit = 4 << 20

// Kept as a narrow reader seam for the disposable subprocess fixture. The
// production reader always validates the frozen immutable package contract.
var piTeamInputDeliveryPackage = piruntime.InputDeliveryPackage

var piTeamHex = regexp.MustCompile(`^[0-9a-f]{64}$`)
var piTeamID = regexp.MustCompile(`^(?:[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)

type piTeamSource struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}
type piTeamLead struct {
	Incarnation string `json:"incarnation"`
	NativeID    string `json:"nativeId,omitempty"`
}
type piTeamMember struct {
	Address        string `json:"address"`
	Incarnation    string `json:"incarnation"`
	NativeID       string `json:"nativeId,omitempty"`
	CreationID     string `json:"creationId,omitempty"`
	InitialInputID string `json:"initialInputId,omitempty"`
}
type piTeamClaim struct {
	Source  piTeamSource                     `json:"source"`
	Session monitoroperation.PiSessionRecord `json:"session"`
	Lead    *piTeamLead                      `json:"lead,omitempty"`
	Members []piTeamMember                   `json:"members"`
}
type piTeamPreflight struct {
	Schema         int                          `json:"schema"`
	Required       bool                         `json:"required"`
	Sessions       []piTeamClaim                `json:"sessions"`
	PiPreparations []web.PiPreparationReference `json:"piPreparations,omitempty"`
	PiRuntimes     []piTeamCurrentRuntime       `json:"piRuntimes,omitempty"`
}

type piTeamCurrentRuntime struct {
	TeamConflictRecovery *piruntime.TeamConflictRecoveryTransition `json:"teamConflictRecovery,omitempty"`
	InputDelivery        bool                                      `json:"inputDelivery,omitempty"`
	Session              monitoroperation.PiSessionRecord          `json:"session"`
	Generation           string                                    `json:"generation"`
	Phase                string                                    `json:"phase"`
}

func (p piTeamPreflight) MarshalJSON() ([]byte, error) {
	type legacy piTeamPreflight
	if p.Schema != 3 {
		return json.Marshal(legacy(p))
	}
	preparations, runtimes := p.PiPreparations, p.PiRuntimes
	if preparations == nil {
		preparations = []web.PiPreparationReference{}
	}
	if runtimes == nil {
		runtimes = []piTeamCurrentRuntime{}
	}
	return json.Marshal(struct {
		Schema         int                          `json:"schema"`
		Required       bool                         `json:"required"`
		Sessions       []piTeamClaim                `json:"sessions"`
		PiPreparations []web.PiPreparationReference `json:"piPreparations"`
		PiRuntimes     []piTeamCurrentRuntime       `json:"piRuntimes"`
	}{p.Schema, p.Required, p.Sessions, preparations, runtimes})
}

type piTeamScanner struct {
	root           string
	workspaces     []string
	count          int
	claimBytes     int
	claims         []piTeamClaim
	monitors       map[string]monitoroperation.PiOperation
	legacyMonitors map[string]bool
	lifecycles     map[string]bool
}

func piTeamHash(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}
func piTeamCanonical(path string) bool {
	return path != "" && filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsAny(path, "\x00\n\r") && utf8.ValidString(path)
}
func piTeamDirectory(path string) ([]os.DirEntry, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm() != 0700 || owner.Uid != uint32(os.Geteuid()) {
		return nil, errors.New("retained Pi namespace must be private and owned")
	}
	return os.ReadDir(path)
}
func piTeamRead(path string, limit int) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || owner.Uid != uint32(os.Geteuid()) || info.Size() <= 0 || info.Size() > int64(limit) {
		return nil, errors.New("retained Pi record must be private, owned and bounded")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || len(data) > limit || !utf8.Valid(data) {
		return nil, errors.New("invalid retained record size or encoding")
	}
	return data, nil
}
func piTeamHeader(data []byte, limit int) (int, error) {
	var fields map[string]json.RawMessage
	if err := monitoroperation.DecodeMixedPiRecord(data, &fields, limit); err != nil || fields == nil {
		return 0, errors.New("invalid retained record JSON")
	}
	var schema int
	if json.Unmarshal(fields["schema"], &schema) != nil || schema < 1 || schema > 6 {
		return 0, errors.New("unsupported retained record schema")
	}
	if schema == 1 {
		for _, field := range []string{"backend", "backendContract", "sessionIncarnation", "leadIncarnation", "session"} {
			if _, mixed := fields[field]; mixed {
				return 0, errors.New("mixed legacy/Pi retained record")
			}
		}
	}
	return schema, nil
}
func piTeamKnownLock(kind, name string) bool {
	switch kind {
	case "roster":
		stem, lock := strings.CutSuffix(name, ".lock")
		if !lock {
			return false
		}
		if slug, digest, conversation := strings.Cut(stem, ".conversation-"); conversation {
			return session.ValidSlug(slug) && piTeamHex.MatchString(digest)
		}
		return session.ValidSlug(strings.TrimSuffix(stem, ".operation"))
	case "monitor":
		return name == ".admission.lock" || strings.HasSuffix(name, ".json.lock") && piTeamID.MatchString(strings.TrimSuffix(name, ".json.lock"))
	case "communication":
		return name == "state.lock"
	case "observer":
		return strings.HasSuffix(name, ".json.lock") && piTeamHex.MatchString(strings.TrimSuffix(name, ".json.lock"))
	}
	return false
}

// Inventory every namespace, including ones that no registered workspace owns.
// Atomic temp files are unresolved artifacts, not permission to omit state.
func (s *piTeamScanner) inventory(ctx context.Context, namespace, kind string, limit int, consume func(string, string, []byte, int) error) error {
	base := filepath.Join(s.root, namespace)
	entries, err := piTeamDirectory(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	owners := map[string]string{}
	for _, workspace := range s.workspaces {
		key := piTeamHash(workspace)
		if kind == "roster" {
			key = filepath.Base(userstate.WorkspaceDirectory(s.root, namespace, workspace))
		}
		owners[key] = workspace
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		directory := filepath.Join(base, entry.Name())
		files, err := piTeamDirectory(directory)
		if err != nil {
			return err
		}
		for _, file := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			path := filepath.Join(directory, file.Name())
			if kind == "monitor" && file.Name() == "observers" {
				if owners[entry.Name()] == "" {
					return errors.New("orphan retained monitor observer store")
				}
				if err := s.monitorObservers(ctx, path, owners[entry.Name()], limit); err != nil {
					return err
				}
				continue
			}
			if piTeamKnownLock(kind, file.Name()) {
				stat, err := os.Lstat(path)
				if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm() != 0600 || stat.Size() != 0 {
					return errors.New("invalid retained store lock")
				}
				owner, ok := stat.Sys().(*syscall.Stat_t)
				if !ok || owner.Uid != uint32(os.Geteuid()) {
					return errors.New("foreign retained store lock")
				}
				continue
			}
			if kind == "monitor" && owners[entry.Name()] != "" {
				recognized, err := s.monitorSidecar(owners[entry.Name()], path, limit)
				if err != nil {
					return err
				}
				if recognized {
					continue
				}
			}
			// Roster discovery owns canonical JSON, not visible ancillary files.
			// Hidden writer residues and unknown lock names remain unresolved.
			if kind == "roster" && owners[entry.Name()] != "" && !strings.HasPrefix(file.Name(), ".") &&
				!strings.HasSuffix(file.Name(), ".json") && !strings.HasSuffix(file.Name(), ".lock") {
				stat, err := os.Lstat(path)
				if err != nil {
					return err
				}
				owner, ok := stat.Sys().(*syscall.Stat_t)
				if !ok || !stat.Mode().IsRegular() || stat.Mode().Perm() != 0600 || owner.Uid != uint32(os.Geteuid()) {
					return errors.New("ancillary roster file must be private, regular and owned")
				}
				continue
			}
			if !strings.HasSuffix(file.Name(), ".json") || owners[entry.Name()] == "" {
				return fmt.Errorf("unknown or orphan retained %s artifact", kind)
			}
			s.count++
			if s.count > 65536 {
				return errors.New("retained Pi record inventory exceeds limit")
			}
			data, err := piTeamRead(path, limit)
			if err != nil {
				return err
			}
			schema, err := piTeamHeader(data, limit)
			if err == nil && schema == 6 && kind != "roster" {
				err = errors.New("unsupported schema for retained store")
			}
			if err == nil {
				err = consume(owners[entry.Name()], path, data, schema)
			}
			if err != nil {
				return fmt.Errorf("invalid retained %s record: %w", kind, err)
			}
		}
	}
	return nil
}

func (s *piTeamScanner) monitorSidecar(workspace, path string, limit int) (bool, error) {
	id, suffix, ok := strings.Cut(filepath.Base(path), ".json.")
	if !ok || !piTeamID.MatchString(id) {
		return false, nil
	}
	ownerDigest, canceled := strings.CutPrefix(suffix, "canceled-")
	if suffix != "source" && (!canceled || !piTeamHex.MatchString(ownerDigest)) {
		return false, nil
	}
	s.count++
	if s.count > 65536 {
		return false, errors.New("retained Pi record inventory exceeds limit")
	}
	receipt, err := piTeamRead(path, 128)
	if err != nil {
		return false, err
	}
	if canceled {
		// The receipt can precede registration and fences only the named
		// lead. An operation with another owner can still use the same ID.
		if string(receipt) != id+"\n" {
			return false, errors.New("invalid monitor cancellation receipt")
		}
		return true, nil
	}
	operation, err := piTeamRead(strings.TrimSuffix(path, ".source"), limit)
	if err != nil {
		return false, err
	}
	store, err := monitoroperation.NewStore(s.root, workspace)
	if err != nil {
		return false, err
	}
	return true, store.ValidateRetainedSourceReceipt(id, operation, receipt)
}

func (s *piTeamScanner) monitorObservers(ctx context.Context, directory, workspace string, limit int) error {
	files, err := piTeamDirectory(directory)
	if err != nil {
		return err
	}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !strings.HasSuffix(file.Name(), ".json") || !piTeamID.MatchString(strings.TrimSuffix(file.Name(), ".json")) {
			return errors.New("unknown retained monitor observer artifact")
		}
		s.count++
		if s.count > 65536 {
			return errors.New("retained Pi record inventory exceeds limit")
		}
		data, err := piTeamRead(filepath.Join(directory, file.Name()), limit)
		if err != nil {
			return err
		}
		record, err := monitoroperation.DecodeObserverRecord(data)
		if err != nil {
			return fmt.Errorf("invalid retained monitor observer: %w", err)
		}
		if record.Workspace != workspace || file.Name() != record.ID+".json" {
			return errors.New("monitor observer storage identity differs")
		}
		if _, err := os.Lstat(filepath.Join(filepath.Dir(directory), file.Name())); err == nil {
			return errors.New("duplicate native or Pi monitor observer identity")
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (s *piTeamScanner) claim(kind, id string, scope monitoroperation.PiSessionRecord, lead *piTeamLead, members ...piTeamMember) error {
	registered := false
	for _, workspace := range s.workspaces {
		if workspace == scope.Workspace {
			registered = true
			break
		}
	}
	if !registered || scope.Validate() != nil || len(id) == 0 || len(id) > 256 || !utf8.ValidString(id) || strings.ContainsRune(id, 0) {
		return errors.New("invalid retained Pi source identity")
	}
	if members == nil {
		members = []piTeamMember{}
	}
	claim := piTeamClaim{Source: piTeamSource{kind, id}, Session: scope, Lead: lead, Members: members}
	encoded, err := json.Marshal(claim)
	if err != nil {
		return err
	}
	s.claimBytes += len(encoded) + 1
	if s.claimBytes > piTeamOutputLimit-64 {
		return errors.New("retained Pi preflight output exceeds limit")
	}
	s.claims = append(s.claims, claim)
	return nil
}
func (s *piTeamScanner) roster(workspace, path string, data []byte, schema int) error {
	record, err := teamruntime.DecodeRosterRecord(data)
	if err != nil {
		return err
	}
	slug := strings.TrimSuffix(filepath.Base(path), ".json")
	if schema == 6 {
		if record.Snajpagent == nil || record.Snajpagent.Workspace != workspace || record.Snajpagent.Slug != slug {
			return errors.New("managed roster path differs")
		}
		// Native inventory owns these claims. The Pi result must not promote
		// a snajpagent roster into a Pi execution or package requirement.
		return nil
	}
	if schema == 1 {
		if record.Legacy == nil || record.Legacy.Workspace != workspace || record.Legacy.Slug != slug {
			return errors.New("legacy roster path differs")
		}
		return nil
	}
	r := record.Pi
	if r == nil || r.Workspace != workspace || r.Slug != slug {
		return errors.New("Pi roster path differs")
	}
	members := []piTeamMember{}
	for _, member := range r.Members {
		members = append(members, piTeamMember{Address: member.Address, Incarnation: member.Incarnation, CreationID: member.CreationID, InitialInputID: member.InitialInputID})
	}
	return s.claim("roster", slug, r.Scope(), &piTeamLead{Incarnation: r.LeadIncarnation}, members...)
}
func (s *piTeamScanner) monitor(workspace, path string, data []byte, schema int) error {
	if schema == 1 {
		if s.legacyMonitors == nil {
			s.legacyMonitors = map[string]bool{}
		}
		if s.legacyMonitors[workspace] {
			return nil
		}
		store, err := monitoroperation.NewStore(s.root, workspace)
		if err != nil {
			return err
		}
		_, err = store.List(context.Background(), "")
		if err == nil {
			s.legacyMonitors[workspace] = true
		}
		return err
	}
	op, err := monitoroperation.DecodePiOperation(data)
	if err != nil {
		return err
	}
	if op.Workspace != workspace || filepath.Base(path) != op.ID+".json" {
		return errors.New("Pi monitor path differs")
	}
	key := workspace + "\x00" + op.ID
	if _, duplicate := s.monitors[key]; duplicate {
		return errors.New("duplicate original monitor operation")
	}
	s.monitors[key] = op
	if err := s.claim("monitor", op.ID, op.Owner.Session, &piTeamLead{Incarnation: op.Owner.Lead.Incarnation, NativeID: op.Owner.Lead.NativeID}); err != nil {
		return err
	}
	for _, event := range op.Events {
		if event.Delivery.PiDelivery != nil {
			c := event.Delivery.PiDelivery.Input.Conversation
			if err := s.claim("monitor", event.ID, c.Session, nil, piTeamMember{Address: c.Member, Incarnation: c.Incarnation, NativeID: c.NativeID}); err != nil {
				return err
			}
		}
	}
	if op.Resolution != nil {
		c := op.Resolution.Lead
		return s.claim("monitor", op.Resolution.ID, c.Session, &piTeamLead{Incarnation: c.Incarnation, NativeID: c.NativeID})
	}
	return nil
}
func (s *piTeamScanner) communication(workspace, path string, data []byte, schema int) error {
	if filepath.Base(path) != "state.json" {
		return errors.New("communication aggregate path differs")
	}
	if schema == 1 {
		return communication.ValidateCommunicationRecord(data, workspace)
	}
	state, err := communication.DecodePiCommunication(data)
	if err != nil {
		return err
	}
	if state.Workspace != workspace {
		return errors.New("communication workspace differs")
	}
	before := len(s.claims)
	native := false
	endpoint := func(kind, id string, e communication.EndpointRecord) error {
		native = native || e.Snajpagent != nil
		if e.Pi == nil {
			return nil
		}
		return s.claim(kind, id, e.Pi.Session, &piTeamLead{Incarnation: e.Pi.LeadIncarnation, NativeID: e.Pi.NativeID})
	}
	for _, grant := range state.Grants {
		for _, e := range []communication.EndpointRecord{grant.A, grant.B} {
			if err := endpoint("communication_grant", grant.ID, e); err != nil {
				return err
			}
		}
	}
	for _, message := range state.Messages {
		for _, e := range []communication.EndpointRecord{message.From, message.To} {
			if err := endpoint("communication_message", message.ID, e); err != nil {
				return err
			}
		}
	}
	if len(s.claims) == before && !native {
		return errors.New("orphan schema-2 communication has no original Pi fence owner")
	}
	return nil
}
func (s *piTeamScanner) observer(workspace, path string, data []byte, schema int) error {
	key := strings.TrimSuffix(filepath.Base(path), ".json")
	if schema == 1 {
		var header progressobserver.State
		if err := json.Unmarshal(data, &header); err != nil || header.Root == "" || key != piTeamHash(header.Root) {
			return errors.New("legacy observer path differs")
		}
		_, err := (progressobserver.Store{Directory: filepath.Dir(path)}).Load(header.Root)
		return err
	}
	state, err := progressobserver.DecodePiState(data)
	if err != nil {
		return err
	}
	if state.Session.Workspace != workspace || key != piTeamHash("pi:"+state.Session.Incarnation+":"+state.LeadIncarnation) {
		return errors.New("Pi observer path differs")
	}
	members := []piTeamMember{}
	if state.Pending != nil && state.Pending.Conversation != nil {
		c := state.Pending.Conversation
		members = append(members, piTeamMember{Address: c.Member, Incarnation: c.Incarnation, NativeID: c.NativeID})
	}
	return s.claim("observer", key, state.Session, &piTeamLead{Incarnation: state.LeadIncarnation}, members...)
}

func (s *piTeamScanner) domains(ctx context.Context) error {
	for _, store := range []struct {
		namespace, kind string
		limit           int
		consume         func(string, string, []byte, int) error
	}{
		{"codex-teams", "roster", 256 << 10, s.roster},
		{"monitor-operations", "monitor", 512 << 10, s.monitor},
		{"session-communication", "communication", 16 << 20, s.communication},
		{"progress-observers", "observer", 64 << 10, s.observer},
	} {
		if err := s.inventory(ctx, store.namespace, store.kind, store.limit, store.consume); err != nil {
			return err
		}
	}
	return nil
}

func (s *piTeamScanner) utilities(records []piruntime.UtilityRetention) error {
	matched := map[string]bool{}
	for _, record := range records {
		s.count += 1 + len(record.Receipts)
		if s.count > 65536 {
			return errors.New("retained Pi record inventory exceeds limit")
		}
		utility := record.Utility
		op, ok := s.monitors[utility.Session.Workspace+"\x00"+utility.OperationID]
		if !ok || !op.Launch.CreateAttempted || op.Owner.Session.Ref() != utility.Session || op.Launch.Utility.Incarnation != utility.Incarnation || op.Launch.Utility.NativeID != utility.NativeID || op.Launch.CreationID != record.CreationID || op.Launch.Generation != record.Generation || op.Launch.Settings.Runtime() != record.InitialSettings || record.Settings != record.InitialSettings {
			return errors.New("utility mapping disagrees with original monitor launch")
		}
		matched[utility.Session.Workspace+"\x00"+utility.OperationID] = true
		lead := &piTeamLead{Incarnation: op.Owner.Lead.Incarnation, NativeID: op.Owner.Lead.NativeID}
		if err := s.claim("utility_mapping", utility.OperationID, op.Owner.Session, lead); err != nil {
			return err
		}
		for _, receipt := range record.Receipts {
			input := piruntime.SendInput{Message: op.Launch.Envelope, ActionContext: "monitor-launch:" + op.ID, Retry: false}
			if receipt.Schema != 2 || receipt.OwnerKind != "utility" || op.Launch.Input == nil || receipt.Ref.Utility != utility || receipt.Ref.OperationID != op.Launch.MessageID || receipt.Ref.Action != "send" || receipt.Ref.Digest != op.Launch.Input.Digest || receipt.Generation != op.Launch.Generation || receipt.Settings != record.InitialSettings || receipt.Input != input || receipt.Ref.Digest != piruntime.UtilitySubmissionDigest(receipt.Ref, input, receipt.Settings) {
				return errors.New("utility receipt disagrees with original monitor input")
			}
			if op.Launch.Outcome == "accepted" && receipt.Phase != "Accepted" || op.Launch.Outcome == "not_submitted" && receipt.Phase != "NotSubmitted" {
				return errors.New("utility receipt contradicts terminal monitor outcome")
			}
			if err := s.claim("utility_receipt", receipt.Ref.OperationID, op.Owner.Session, lead); err != nil {
				return err
			}
		}
	}
	for key, op := range s.monitors {
		if (op.Launch.Utility.NativeID != "" || op.Launch.Input != nil) && !matched[key] {
			return errors.New("monitor native launch lost its original utility mapping")
		}
	}
	return nil
}

func (s *piTeamScanner) result() (piTeamPreflight, error) {
	identities := map[string]piTeamMember{}
	incarnations := map[string]string{}
	for _, claim := range s.claims {
		key := claim.Session.Workspace + "\x00" + claim.Session.Slug + "\x00" + claim.Session.Incarnation
		liveKey := claim.Session.Workspace + "\x00" + claim.Session.Slug
		if !s.lifecycles[key] {
			if previous := incarnations[liveKey]; previous != "" && previous != claim.Session.Incarnation {
				return piTeamPreflight{}, errors.New("conflicting retained session incarnations")
			}
			incarnations[liveKey] = claim.Session.Incarnation
		}
		if previous := incarnations[key]; previous != "" && previous != claim.Session.Incarnation {
			return piTeamPreflight{}, errors.New("conflicting retained session incarnations")
		}
		incarnations[key] = claim.Session.Incarnation
		members := append([]piTeamMember{}, claim.Members...)
		if claim.Lead != nil {
			members = append(members, piTeamMember{Address: "lead", Incarnation: claim.Lead.Incarnation, NativeID: claim.Lead.NativeID})
		}
		for _, member := range members {
			memberKey := key + "\x00" + member.Address
			previous := identities[memberKey]
			if previous.Incarnation != "" && previous.Incarnation != member.Incarnation || previous.NativeID != "" && member.NativeID != "" && previous.NativeID != member.NativeID || previous.CreationID != "" && member.CreationID != "" && previous.CreationID != member.CreationID || previous.InitialInputID != "" && member.InitialInputID != "" && previous.InitialInputID != member.InitialInputID {
				return piTeamPreflight{}, errors.New("conflicting retained member claims")
			}
			if member.NativeID == "" {
				member.NativeID = previous.NativeID
			}
			if member.CreationID == "" {
				member.CreationID = previous.CreationID
			}
			if member.InitialInputID == "" {
				member.InitialInputID = previous.InitialInputID
			}
			identities[memberKey] = member
		}
	}
	for i := range s.claims {
		sort.Slice(s.claims[i].Members, func(a, b int) bool { return s.claims[i].Members[a].Address < s.claims[i].Members[b].Address })
	}
	sort.Slice(s.claims, func(i, j int) bool {
		a, b := s.claims[i], s.claims[j]
		ak := []string{a.Session.Workspace, a.Session.Slug, a.Session.Incarnation, a.Source.Kind, a.Source.ID}
		bk := []string{b.Session.Workspace, b.Session.Slug, b.Session.Incarnation, b.Source.Kind, b.Source.ID}
		for n := range ak {
			if ak[n] != bk[n] {
				return ak[n] < bk[n]
			}
		}
		aw, _ := json.Marshal(a)
		bw, _ := json.Marshal(b)
		return string(aw) < string(bw)
	})
	claims := []piTeamClaim{}
	for _, claim := range s.claims {
		if len(claims) == 0 || !reflect.DeepEqual(claims[len(claims)-1], claim) {
			claims = append(claims, claim)
		}
	}
	return piTeamPreflight{Schema: 1, Required: len(claims) != 0, Sessions: claims}, nil
}

type piTeamWorkspaceFlags []string

func (f *piTeamWorkspaceFlags) String() string         { return strings.Join(*f, ",") }
func (f *piTeamWorkspaceFlags) Set(value string) error { *f = append(*f, value); return nil }

func piTeamPreflightCommand(args []string) error {
	return piTeamPreflightWithServingPair(args, readPortalServingPair)
}

func piTeamPreflightWithServingPair(args []string, readPair func(serveOptions, bool) (*portalServingSelection, error)) (resultErr error) {
	defer func() {
		if resultErr != nil && len(resultErr.Error()) > 4000 {
			message := resultErr.Error()[:4000]
			for !utf8.ValidString(message) {
				message = message[:len(message)-1]
			}
			resultErr = errors.New(message)
		}
	}()
	rootFlags := 0
	for _, arg := range args {
		if strings.SplitN(strings.TrimLeft(arg, "-"), "=", 2)[0] == "state-root" {
			rootFlags++
		}
	}
	if rootFlags != 1 {
		return errors.New("pi-team-preflight requires exactly one --state-root")
	}
	flags := flag.NewFlagSet("pi-team-preflight", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	root := flags.String("state-root", "", "explicit private state root")
	source := flags.String("source-package", "", "selected package for unissued Pi preparations")
	target := flags.String("target-package", "", "candidate package for retained Pi subscription")
	pairedName := flags.String("paired-workspace-name", "", "registered workspace name for the candidate viewer")
	pairedRoot := flags.String("paired-workspace-root", "", "registered workspace root for the candidate viewer")
	var workspaces piTeamWorkspaceFlags
	flags.Var(&workspaces, "workspace", "registered canonical workspace (repeatable)")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || !piTeamCanonical(*root) || len(workspaces) > 1024 {
		return errors.New("pi-team-preflight requires one canonical --state-root and unique --workspace roots")
	}
	var packages *web.PiDirectPackagePreflight
	if *source != "" || *target != "" {
		if !piTeamCanonical(*source) || !piTeamCanonical(*target) {
			return errors.New("Pi package compatibility requires canonical source and target paths")
		}
		packages = &web.PiDirectPackagePreflight{Source: *source, Target: *target}
	}
	seen := map[string]bool{}
	for _, workspace := range workspaces {
		if !piTeamCanonical(workspace) || seen[workspace] {
			return errors.New("invalid or duplicate preflight workspace")
		}
		seen[workspace] = true
	}
	paired := false
	flags.Visit(func(flag *flag.Flag) {
		paired = paired || flag.Name == "paired-workspace-name" || flag.Name == "paired-workspace-root"
	})
	if paired {
		if packages == nil || *source != *target || !workspaceNamePattern.MatchString(*pairedName) || !seen[*pairedRoot] {
			return errors.New("paired Daybreak inventory requires a scoped workspace and one original runtime package")
		}
		selection, err := readPair(serveOptions{
			workspaceName: *pairedName, workspace: *pairedRoot, packageRoot: *source, pairedCommand: true,
		}, false)
		if err != nil || selection.declaredPrimary == "" {
			return errors.New("paired Daybreak inventory requires the declared candidate viewer")
		}
		// In nested pairing selection.packageRoot is the incumbent. Only the
		// candidate executable can identify the package carrying this policy.
		policy, err := teamruntime.LoadDaybreakStartingPolicy(filepath.Dir(filepath.Dir(selection.executable)))
		if err != nil {
			return err
		}
		primary, err := teamruntime.LoadDaybreakStartingPolicy(selection.primaryPackage())
		if err != nil {
			return err
		}
		packages.PairedCodexPolicy = &web.PairedCodexPreparationPolicy{Workspace: *pairedRoot, Policy: policy, Direct: primary}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	preparations, err := packages.InspectPreparations(ctx, *root, workspaces)
	if err != nil {
		return err
	}
	result := piTeamPreflight{Schema: 1, Sessions: []piTeamClaim{}}
	if len(workspaces) == 0 {
		if _, err := inputdelivery.InspectAll(ctx, *root, workspaces); err != nil {
			return err
		}
	}
	// The no-roots host path separately retains require_empty_team_namespaces!.
	// Native readers require real registered scopes; a preparation has none.
	if len(workspaces) != 0 {
		result, err = piTeamSessionPreflight(ctx, *root, workspaces, packages)
		if err != nil {
			return err
		}
	}
	if len(preparations) != 0 {
		result.Schema = 2
		for _, reference := range preparations {
			if reference.Schema == 3 {
				result.Schema = 3
			}
		}
		if result.Schema == 2 && len(result.PiRuntimes) == 0 {
			for i := range preparations {
				preparations[i].Schema = 0
			}
		}
		result.PiPreparations = preparations
	}
	if len(result.PiRuntimes) != 0 {
		result.Schema = 3
	}
	data, err := json.Marshal(result)
	if err != nil || len(data)+1 > piTeamOutputLimit {
		return errors.New("retained Pi preflight output exceeds limit")
	}
	_, err = os.Stdout.Write(append(data, '\n'))
	return err
}

func piTeamSessionPreflight(ctx context.Context, root string, workspaces []string, packages *web.PiDirectPackagePreflight) (piTeamPreflight, error) {
	scanner := &piTeamScanner{root: root, workspaces: workspaces, claims: []piTeamClaim{}, monitors: map[string]monitoroperation.PiOperation{}, lifecycles: map[string]bool{}}
	directLifecycles := map[monitoroperation.PiSessionRecord]bool{}
	terminals := map[piruntime.RuntimeRef]session.PiLifecycleCapture{}
	for _, workspace := range workspaces {
		captures, err := session.InspectRetainedPiLifecycles(ctx, root, workspace, web.ValidateSnajpagentArchivedRecord)
		if err != nil {
			return piTeamPreflight{}, err
		}
		for _, capture := range captures {
			if capture.Terminal != nil {
				scanner.lifecycles[capture.Ref().Workspace+"\x00"+capture.Ref().Slug+"\x00"+capture.Ref().Incarnation] = true
			}
			scope := monitoroperation.PiSessionRecord{Workspace: workspace, Slug: capture.Binding.Slug, Incarnation: capture.Binding.SessionIncarnation}
			members := []piTeamMember{}
			for _, member := range capture.Members {
				native := ""
				if member.Conversation != nil {
					native = member.Conversation.NativeID
				}
				if packages != nil && member.Slot.InitialSettings.Subscription != "" {
					directLifecycles[scope] = true
					if capture.Terminal != nil {
						terminals[capture.Runtime] = capture
					}
				}
				members = append(members, piTeamMember{Address: member.Slot.Member, Incarnation: member.Slot.Incarnation, CreationID: member.Slot.CreationID, InitialInputID: member.Slot.InitialInputID, NativeID: native})
			}
			if err := scanner.claim("lifecycle", piTeamHash(capture.Runtime.RequestID), scope, nil, members...); err != nil {
				return piTeamPreflight{}, err
			}
		}
	}
	if err := scanner.domains(ctx); err != nil {
		return piTeamPreflight{}, err
	}
	utilities, err := piruntime.InspectRetainedUtilities(ctx, root, workspaces)
	if err != nil {
		return piTeamPreflight{}, err
	}
	if err := scanner.utilities(utilities); err != nil {
		return piTeamPreflight{}, err
	}
	for _, store := range []struct{ kind, name string }{{"pi-questions", "questions.json"}, {"pi-plans", "plans.json"}} {
		if err := scanner.workflowRecords(ctx, store.kind, store.name); err != nil {
			return piTeamPreflight{}, err
		}
	}
	conversations, runtimes, err := piruntime.InspectRetainedConversationsAndRuntimes(ctx, root, workspaces)
	if err != nil {
		return piTeamPreflight{}, err
	}
	if err := scanner.workflowConversations(conversations); err != nil {
		return piTeamPreflight{}, err
	}
	queueRefs, err := inputdelivery.InspectAll(ctx, root, workspaces)
	if err != nil {
		return piTeamPreflight{}, err
	}
	for _, ref := range queueRefs {
		scope := monitoroperation.PiSessionRecord{Workspace: ref.Session.Workspace, Slug: ref.Session.Slug, Incarnation: ref.Session.Incarnation}
		var lead *piTeamLead
		members := []piTeamMember{}
		if ref.Member == "lead" {
			lead = &piTeamLead{Incarnation: ref.Incarnation, NativeID: ref.NativeID}
		} else {
			members = append(members, piTeamMember{Address: ref.Member, Incarnation: ref.Incarnation, NativeID: ref.NativeID})
		}
		if err := scanner.claim("portal_delivery", inputdelivery.Digest(ref), scope, lead, members...); err != nil {
			return piTeamPreflight{}, err
		}
	}
	result, err := scanner.result()
	if err != nil {
		return piTeamPreflight{}, err
	}
	for _, retained := range runtimes {
		ref := retained.Runtime
		scope := monitoroperation.PiSessionRecord{Workspace: ref.Session.Workspace, Slug: ref.Session.Slug, Incarnation: ref.Session.Incarnation}
		if retained.DirectOriginPackage != "" {
			delete(directLifecycles, scope)
		}
		terminal, stopped := terminals[ref]
		var proof *session.PiLifecycleCapture
		if stopped {
			proof = &terminal
		}
		if err := packages.CheckRuntime(retained, proof); err != nil {
			return piTeamPreflight{}, errors.New("retained Pi subscription runtime is incompatible with target package")
		}
		inputDelivery, err := piTeamInputDeliveryPackage(retained.AppStorePath)
		if err != nil {
			return piTeamPreflight{}, err
		}
		result.PiRuntimes = append(result.PiRuntimes, piTeamCurrentRuntime{
			Session:    scope,
			Generation: ref.Generation, Phase: retained.Phase, InputDelivery: inputDelivery, TeamConflictRecovery: retained.TeamConflictRecovery})
	}
	if len(directLifecycles) != 0 {
		return piTeamPreflight{}, errors.New("retained Pi subscription runtime is incompatible with target package")
	}
	sort.Slice(result.PiRuntimes, func(i, j int) bool {
		a, b := result.PiRuntimes[i].Session, result.PiRuntimes[j].Session
		if a.Workspace != b.Workspace {
			return a.Workspace < b.Workspace
		}
		if a.Slug != b.Slug {
			return a.Slug < b.Slug
		}
		return a.Incarnation < b.Incarnation
	})
	if len(result.PiRuntimes) != 0 {
		result.Schema = 3
	}
	return result, nil
}
