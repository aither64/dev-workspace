//go:build linux

package teamruntime

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/inputadapter"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

var (
	ErrSnajpagentTeamUnavailable = errors.New("snajpagent Team delivery is unavailable")
	ErrSnajpagentTeamHeld        = errors.New("snajpagent Team delivery is held")
	ErrSnajpagentTeamConflict    = errors.New("snajpagent Team delivery conflicts with retained state")
	ErrSnajpagentTeamPolicy      = errors.New("snajpagent Team delivery policy refused")
	errSnajpagentTeamIDCollision = errors.New("snajpagent Team native request ID is already claimed")
)

var snajpagentTeamMember = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// SnajpagentTeamCaller is captured by the authenticated owner channel. It is
// deliberately separate from assignment and report arguments.
type SnajpagentTeamCaller struct {
	Session             agentbackend.SessionRef
	Member, Incarnation string
	Identity            backend.Identity
	Owner               sessionview.Identity
}

type SnajpagentTeamAssignment struct {
	MessageID string
	To        string
	Text      string
}

type SnajpagentTeamReport struct {
	MessageID    string
	AssignmentID string
	Text         string
}

// SnajpagentTeamMemberRoute is the admitted member conversation before its
// owner instance is learned from the v2 start receipt.
type SnajpagentTeamMemberRoute struct {
	Session             agentbackend.SessionRef
	Member, Incarnation string
	ScopeKey            string
	Directory           string
	Executable          string
	Cgroup              string
}

// SnajpagentTeamLease retains current admission across one bounded operation.
// Check revalidates the same grant and lifecycle facts immediately before a
// write or effect. Release relinquishes the caller-owned locks.
type SnajpagentTeamLease struct {
	Check   func(context.Context) error
	Release func()
}

type SnajpagentTeamAssignmentAdmission struct {
	SnajpagentTeamLease
	Lead       SnajpagentTeamCaller
	AddID      string
	Member     SnajpagentTeamMemberRoute
	WorkerHost supervisor.WorkerHostRef
	Worker     supervisor.WorkerRequestRef
	// Stage publishes the exact fresh managed New request after assignment
	// reservation. Its argument commits to the sole permitted initial input.
	// A nil Stage preserves the private ordinary-worker fixture path.
	Stage func(context.Context, string) (supervisor.WorkerRequestRef, error)
	Ready func(context.Context, SnajpagentTeamAssignmentResult) error
}

type SnajpagentTeamReportAdmission struct {
	SnajpagentTeamLease
	Member         SnajpagentTeamCaller
	Lead           SnajpagentTeamCaller
	LeadOwner      ownerlaunch.Owner
	LeadDotdir     string
	LeadExecutable string
	LeadCgroup     string
	TurnID         string
	Predecessors   *SnajpagentReportPredecessors
	Historical     func(context.Context, ownerlaunch.Owner, sessionview.Identity, uint64) (*SnajpagentReportPredecessors, error)
}

// SnajpagentReportPredecessors comes only from the published lifecycle
// mapping. Original assignments and terminal reports remain with these owners.
type SnajpagentReportPredecessors struct {
	Lead, Member ownerlaunch.Owner
}

// SnajpagentTeamAdmission supplies caller-authenticated, current authority.
// The implementation owns roster, binding, role, lifecycle and archive checks.
type SnajpagentTeamAdmission interface {
	Assign(context.Context, SnajpagentTeamCaller, SnajpagentTeamAssignment) (SnajpagentTeamAssignmentAdmission, error)
	Report(context.Context, SnajpagentTeamCaller, SnajpagentTeamReport) (SnajpagentTeamReportAdmission, error)
}

// SnajpagentMemberControl is the injected, already-attested original-server v2
// worker exchange. A terminal receipt is usable only when that server synced
// its terminal record before replying and its invocation-local in-process
// witness still matches. Start is called only after durable issuance; all
// subsequent recovery uses Inspect on the same server.
type SnajpagentMemberControl interface {
	Start(context.Context, supervisor.WorkerWireRequest) (supervisor.WorkerWireReply, error)
	Inspect(context.Context, supervisor.WorkerWireRequest) (supervisor.WorkerWireReply, error)
}

type SnajpagentTeamState string

const (
	SnajpagentTeamReserved     SnajpagentTeamState = "reserved"
	SnajpagentTeamWorkerIssued SnajpagentTeamState = "worker_issued"
	SnajpagentTeamWorkerProved SnajpagentTeamState = "worker_proved"
	SnajpagentTeamInputIssued  SnajpagentTeamState = "input_issued"
	SnajpagentTeamPending      SnajpagentTeamState = "pending"
	SnajpagentTeamAccepted     SnajpagentTeamState = "accepted"
	SnajpagentTeamRefused      SnajpagentTeamState = "refused"
	SnajpagentTeamUnknown      SnajpagentTeamState = "unknown"
)

type SnajpagentTeamAssignmentResult struct {
	State     SnajpagentTeamState
	MessageID string
	NativeID  string
	Worker    *supervisor.WorkerReceipt
	Receipt   *sessionview.Receipt
	Ready     bool
}

type SnajpagentTeamReportResult struct {
	State        SnajpagentTeamState
	MessageID    string
	NativeID     string
	AssignmentID string
	Receipt      *sessionview.TurnReceipt
}

type snajpagentTeamAssignmentRecord struct {
	Schema     int
	Session    agentbackend.SessionRef
	Lead       SnajpagentTeamCaller
	AddID      string
	Member     SnajpagentTeamMemberRoute
	WorkerHost supervisor.WorkerHostRef
	WorkerRef  supervisor.WorkerRequestRef
	MessageID  string
	// FirstInputID is frozen before staging. NativeID is the destination claim
	// acquired only after witnessing the fresh worker and matching its peer.
	FirstInputID string
	NativeID     string
	Wire         string
	State        SnajpagentTeamState
	Worker       *supervisor.WorkerReceipt
	Owner        ownerlaunch.Owner
	Identity     backend.Identity
	Receipt      *sessionview.Receipt
	Ready        bool
}

type snajpagentTeamReportRecord struct {
	Schema         int
	Session        agentbackend.SessionRef
	Member         SnajpagentTeamCaller
	Lead           SnajpagentTeamCaller
	LeadOwner      ownerlaunch.Owner
	LeadDotdir     string
	LeadExecutable string
	LeadCgroup     string
	TurnID         string
	MessageID      string
	NativeID       string
	AssignmentID   string
	Wire           string
	State          SnajpagentTeamState
	Receipt        *sessionview.TurnReceipt
}

// snajpagentTeamRecords is a durable compare-and-swap port. Assignment is
// keyed by session/member so two different first IDs have one winner. Report
// is keyed by session/member/external ID. BindAssignment and ReserveReport
// atomically claim NativeID across every operation in the destination owner's
// namespace. Implementations must durably commit before returning success and
// may return an error after a completed write.
type snajpagentTeamRecords interface {
	Assignment(context.Context, agentbackend.SessionRef, string) (snajpagentTeamAssignmentRecord, bool, error)
	ReserveAssignment(context.Context, snajpagentTeamAssignmentRecord) (snajpagentTeamAssignmentRecord, error)
	BindAssignment(context.Context, snajpagentTeamAssignmentRecord, snajpagentTeamAssignmentRecord) (snajpagentTeamAssignmentRecord, error)
	UpdateAssignment(context.Context, snajpagentTeamAssignmentRecord, snajpagentTeamAssignmentRecord) error
	Report(context.Context, agentbackend.SessionRef, string, string) (snajpagentTeamReportRecord, bool, error)
	ReserveReport(context.Context, snajpagentTeamReportRecord) (snajpagentTeamReportRecord, error)
	UpdateReport(context.Context, snajpagentTeamReportRecord, snajpagentTeamReportRecord) error
}

type SnajpagentTeamDelivery struct {
	Admission SnajpagentTeamAdmission
	Members   SnajpagentMemberControl
	Records   snajpagentTeamRecords

	newNativeID func() (string, error)
	connectView func(context.Context, string, string, ownerlaunch.Owner, string) (*sessionview.Client, func(context.Context) error, error)
}

func (d SnajpagentTeamDelivery) Assign(ctx context.Context, caller SnajpagentTeamCaller, request SnajpagentTeamAssignment) (SnajpagentTeamAssignmentResult, error) {
	if d.Admission == nil || d.Members == nil || d.Records == nil {
		return SnajpagentTeamAssignmentResult{}, ErrSnajpagentTeamUnavailable
	}
	if !validSnajpagentTeamCaller(caller) || caller.Member != "lead" || !validSnajpagentTeamMessage(request.MessageID, request.To, request.Text) || request.To == "lead" {
		return SnajpagentTeamAssignmentResult{}, ErrSnajpagentTeamPolicy
	}
	admission, err := d.Admission.Assign(ctx, caller, request)
	if err != nil {
		return SnajpagentTeamAssignmentResult{}, err
	}
	if admission.Release != nil {
		defer admission.Release()
	}
	if err := validAssignmentAdmission(caller, request, admission); err != nil {
		return SnajpagentTeamAssignmentResult{}, err
	}
	if err := admission.check(ctx); err != nil {
		return SnajpagentTeamAssignmentResult{}, err
	}

	record, found, err := d.Records.Assignment(ctx, admission.Member.Session, admission.Member.Member)
	if err != nil {
		return SnajpagentTeamAssignmentResult{}, err
	}
	if !found {
		record = snajpagentTeamAssignmentRecord{Schema: 1, Session: admission.Member.Session,
			Lead: admission.Lead, AddID: admission.AddID, Member: admission.Member,
			WorkerHost: admission.WorkerHost, WorkerRef: admission.Worker,
			MessageID: request.MessageID,
			Wire:      teamAssignmentEnvelope("lead", request.To, request.Text), State: SnajpagentTeamReserved}
		if admission.Stage != nil {
			record.FirstInputID = snajpagentFirstAssignmentID(record.Member, record.AddID, record.MessageID)
		}
		if err := admission.check(ctx); err != nil {
			return SnajpagentTeamAssignmentResult{}, err
		}
		record, err = d.Records.ReserveAssignment(ctx, record)
		if err != nil {
			return SnajpagentTeamAssignmentResult{}, err
		}
	}
	if err := admission.check(ctx); err != nil {
		return SnajpagentTeamAssignmentResult{}, err
	}
	if !sameAssignment(record, admission, request) {
		return record.assignmentResult(), ErrSnajpagentTeamConflict
	}
	return d.continueAssignment(ctx, admission, record)
}

func (d SnajpagentTeamDelivery) continueAssignment(ctx context.Context, admission SnajpagentTeamAssignmentAdmission, record snajpagentTeamAssignmentRecord) (SnajpagentTeamAssignmentResult, error) {
	if record.State == SnajpagentTeamRefused {
		return checkedAssignmentResult(ctx, admission.SnajpagentTeamLease, record)
	}
	if record.State == SnajpagentTeamAccepted {
		return d.publishReady(ctx, admission, record)
	}

	if record.Worker == nil || record.Worker.State != supervisor.WorkerReady {
		start := false
		if record.State == SnajpagentTeamReserved {
			if admission.Stage != nil {
				ref, err := admission.Stage(ctx, snajpagentFirstAssignmentCommitment(record.FirstInputID, record.Wire))
				if err != nil {
					return record.assignmentResult(), err
				}
				if ref != record.WorkerRef {
					return record.assignmentResult(), ErrSnajpagentTeamConflict
				}
			}
			next := record
			next.State = SnajpagentTeamWorkerIssued
			if err := d.updateAssignment(ctx, admission.SnajpagentTeamLease, record, next); err != nil {
				return record.assignmentResult(), err
			}
			record, start = next, true
		} else if record.State != SnajpagentTeamWorkerIssued && record.State != SnajpagentTeamUnknown && record.State != SnajpagentTeamPending {
			return record.assignmentResult(), ErrSnajpagentTeamConflict
		}
		if err := admission.check(ctx); err != nil {
			return record.assignmentResult(), err
		}
		operation := supervisor.WorkerWireInspect
		if start {
			operation = supervisor.WorkerWireStart
		}
		request := supervisor.WorkerWireRequest{Version: supervisor.MemberWorkerWireVersion,
			Operation: operation, Host: record.WorkerHost, Worker: record.WorkerRef}
		var reply supervisor.WorkerWireReply
		var err error
		if start {
			reply, err = d.Members.Start(ctx, request)
		} else {
			reply, err = d.Members.Inspect(ctx, request)
		}
		if err != nil {
			return record.assignmentResult(), err
		}
		next, terminalErr := applyWorkerReply(record, reply, request)
		if !reflect.DeepEqual(next, record) {
			if err := d.updateAssignment(ctx, admission.SnajpagentTeamLease, record, next); err != nil {
				return record.assignmentResult(), err
			}
			record = next
		}
		if terminalErr != nil || record.Worker == nil || record.Worker.State != supervisor.WorkerReady {
			return record.assignmentResult(), terminalErr
		}
	}

	if record.State == SnajpagentTeamWorkerProved || record.State == SnajpagentTeamInputIssued ||
		record.State == SnajpagentTeamPending || record.State == SnajpagentTeamUnknown {
		return d.assignmentInput(ctx, admission, record)
	}
	return record.assignmentResult(), ErrSnajpagentTeamConflict
}

func (d SnajpagentTeamDelivery) assignmentInput(ctx context.Context, admission SnajpagentTeamAssignmentAdmission, record snajpagentTeamAssignmentRecord) (SnajpagentTeamAssignmentResult, error) {
	if record.Worker == nil || record.Worker.State != supervisor.WorkerReady || record.Worker.Owner.SessionID == "" {
		return record.assignmentResult(), ErrSnajpagentTeamConflict
	}
	connect := d.connectView
	if connect == nil {
		connect = ownerlaunch.ConnectView
	}
	client, peerCheck, err := connect(ctx, record.Member.Directory, record.Member.Executable, record.Worker.Owner, record.Member.Cgroup)
	if err != nil {
		return record.assignmentResult(), err
	}
	defer client.Close()
	check := combineSnajpagentTeamChecks(admission.SnajpagentTeamLease, peerCheck)
	if err := check(ctx); err != nil {
		return record.assignmentResult(), err
	}
	if record.NativeID == "" {
		record, err = d.bindAssignment(ctx, check, record)
		if err != nil {
			return record.assignmentResult(), err
		}
	}
	adapter, identity, err := record.bindInput()
	if err != nil {
		return record.assignmentResult(), err
	}
	dispatch := record.State == SnajpagentTeamWorkerProved
	if dispatch {
		next := record
		next.State = SnajpagentTeamInputIssued
		if err := check(ctx); err != nil {
			return record.assignmentResult(), err
		}
		if err := d.Records.UpdateAssignment(ctx, record, next); err != nil {
			return record.assignmentResult(), err
		}
		record = next
	} else if record.State != SnajpagentTeamInputIssued && record.State != SnajpagentTeamPending && record.State != SnajpagentTeamUnknown {
		return record.assignmentResult(), ErrSnajpagentTeamConflict
	}
	var native inputadapter.Result
	if dispatch {
		checkpointFailed := false
		checkpoint := func(ctx context.Context, pending inputadapter.Result) error {
			next, proofErr := applyInputResult(record, pending)
			if proofErr != nil || next.State != SnajpagentTeamPending || reflect.DeepEqual(next, record) {
				checkpointFailed = true
				return errors.Join(ErrSnajpagentTeamConflict, proofErr)
			}
			if checkErr := check(ctx); checkErr != nil {
				checkpointFailed = true
				return checkErr
			}
			if updateErr := d.Records.UpdateAssignment(ctx, record, next); updateErr != nil {
				checkpointFailed = true
				return updateErr
			}
			if checkErr := check(ctx); checkErr != nil {
				checkpointFailed = true
				return checkErr
			}
			record = next
			return nil
		}
		native, err = adapter.DispatchClientWithPending(ctx, identity, client, check, checkpoint)
		if checkpointFailed {
			return record.assignmentResult(), err
		}
	} else {
		native, err = adapter.LookupClient(ctx, identity, client, check)
	}
	next, proofErr := applyInputResult(record, native)
	if checkErr := check(ctx); checkErr != nil {
		if err != nil {
			return record.assignmentResult(), errors.Join(err, checkErr)
		}
		return record.assignmentResult(), checkErr
	}
	if !reflect.DeepEqual(next, record) {
		if updateErr := d.Records.UpdateAssignment(ctx, record, next); updateErr != nil {
			if err != nil {
				return record.assignmentResult(), errors.Join(err, updateErr)
			}
			return record.assignmentResult(), updateErr
		}
		record = next
	}
	if proofErr != nil {
		if err != nil {
			return record.assignmentResult(), errors.Join(err, proofErr)
		}
		return record.assignmentResult(), proofErr
	}
	if err != nil {
		return record.assignmentResult(), err
	}
	if record.State == SnajpagentTeamAccepted {
		return d.publishReady(ctx, admission, record)
	}
	return record.assignmentResult(), nil
}

func (d SnajpagentTeamDelivery) bindAssignment(ctx context.Context, check func(context.Context) error, record snajpagentTeamAssignmentRecord) (snajpagentTeamAssignmentRecord, error) {
	owner := record.Worker.Owner
	identity := backend.Identity{BackendID: "snajpagent", ScopeKey: record.Member.ScopeKey,
		ConversationID: owner.SessionID, Directory: record.Member.Directory, Generation: owner.InstanceID}
	for range 8 {
		nativeID := record.FirstInputID
		if nativeID == "" {
			var err error
			nativeID, err = d.allocateNativeID()
			if err != nil {
				return record, err
			}
		}
		next := record
		next.NativeID, next.Owner, next.Identity = nativeID, owner, identity
		if err := check(ctx); err != nil {
			return record, err
		}
		bound, err := d.Records.BindAssignment(ctx, record, next)
		if err == nil {
			return bound, nil
		}
		current, found, readErr := d.Records.Assignment(ctx, record.Session, record.Member.Member)
		if readErr == nil && found && sameAssignmentBinding(record, current, owner, identity) {
			return current, nil
		}
		if !errors.Is(err, errSnajpagentTeamIDCollision) {
			if readErr != nil {
				return record, errors.Join(err, readErr)
			}
			return record, err
		}
		if record.FirstInputID != "" {
			return record, ErrSnajpagentTeamConflict
		}
	}
	return record, ErrSnajpagentTeamConflict
}

func sameAssignmentBinding(prior, current snajpagentTeamAssignmentRecord, owner ownerlaunch.Owner, identity backend.Identity) bool {
	if !validAssignmentBinding(current) || current.NativeID == "" || current.Owner != owner || current.Identity != identity {
		return false
	}
	current.NativeID = ""
	current.Owner = ownerlaunch.Owner{}
	current.Identity = backend.Identity{}
	return reflect.DeepEqual(current, prior)
}

func (d SnajpagentTeamDelivery) publishReady(ctx context.Context, admission SnajpagentTeamAssignmentAdmission, record snajpagentTeamAssignmentRecord) (SnajpagentTeamAssignmentResult, error) {
	if record.Ready {
		return checkedAssignmentResult(ctx, admission.SnajpagentTeamLease, record)
	}
	if admission.Ready == nil {
		return record.assignmentResult(), ErrSnajpagentTeamUnavailable
	}
	if err := admission.check(ctx); err != nil {
		return SnajpagentTeamAssignmentResult{}, err
	}
	if err := admission.Ready(ctx, record.assignmentResult()); err != nil {
		return record.assignmentResult(), err
	}
	next := record
	next.Ready = true
	if err := d.updateAssignment(ctx, admission.SnajpagentTeamLease, record, next); err != nil {
		return record.assignmentResult(), err
	}
	return next.assignmentResult(), nil
}

func (d SnajpagentTeamDelivery) Report(ctx context.Context, caller SnajpagentTeamCaller, request SnajpagentTeamReport) (SnajpagentTeamReportResult, error) {
	if d.Admission == nil || d.Records == nil {
		return SnajpagentTeamReportResult{}, ErrSnajpagentTeamUnavailable
	}
	if !validSnajpagentTeamCaller(caller) || caller.Member == "lead" || !validSnajpagentTeamMessage(request.MessageID, "lead", request.Text) || !messageIDPattern.MatchString(request.AssignmentID) || request.MessageID == request.AssignmentID {
		return SnajpagentTeamReportResult{}, ErrSnajpagentTeamPolicy
	}
	admission, err := d.Admission.Report(ctx, caller, request)
	if err != nil {
		return SnajpagentTeamReportResult{}, err
	}
	if admission.Release != nil {
		defer admission.Release()
	}
	if err := validReportAdmission(caller, admission); err != nil {
		return SnajpagentTeamReportResult{}, err
	}
	if err := admission.check(ctx); err != nil {
		return SnajpagentTeamReportResult{}, err
	}
	assignment, found, err := d.Records.Assignment(ctx, caller.Session, caller.Member)
	if err != nil {
		return SnajpagentTeamReportResult{}, err
	}
	if err := admission.check(ctx); err != nil {
		return SnajpagentTeamReportResult{}, err
	}
	assignmentAdmission, err := reportAssignmentAdmission(admission)
	if err != nil {
		return SnajpagentTeamReportResult{}, err
	}
	if !found || assignment.State != SnajpagentTeamAccepted || !assignment.Ready || assignment.MessageID != request.AssignmentID ||
		!assignmentCaller(assignment, assignmentAdmission.Member) || assignment.Lead != assignmentAdmission.Lead {
		return SnajpagentTeamReportResult{}, ErrSnajpagentTeamHeld
	}
	record, found, err := d.Records.Report(ctx, assignment.Session, assignment.Member.Member, request.MessageID)
	if err != nil {
		return SnajpagentTeamReportResult{}, err
	}
	if !found {
		if !lowerHexTeam(admission.TurnID, 32) {
			return SnajpagentTeamReportResult{}, ErrSnajpagentTeamHeld
		}
		record, err = d.reserveReport(ctx, admission, caller, request, assignment)
		if err != nil {
			return record.reportResult(), err
		}
	}
	if err := admission.check(ctx); err != nil {
		return SnajpagentTeamReportResult{}, err
	}
	if !sameReport(record, admission, caller, request) {
		if record.State == SnajpagentTeamAccepted || record.State == SnajpagentTeamRefused {
			historical := assignmentAdmission
			if admission.Historical != nil && record.Receipt != nil {
				pair, err := admission.Historical(ctx, record.LeadOwner, record.Member.Owner, record.Receipt.Sequence)
				if err != nil || pair == nil {
					return SnajpagentTeamReportResult{}, ErrSnajpagentTeamHeld
				}
				historical = admission
				historical.Predecessors = pair
				historical, err = reportAssignmentAdmission(historical)
				if err != nil {
					return SnajpagentTeamReportResult{}, err
				}
			}
			if admission.Predecessors != nil && sameReport(record, historical, historical.Member, request) {
				return checkedReportResult(ctx, admission.SnajpagentTeamLease, record)
			}
		}
		return record.reportResult(), ErrSnajpagentTeamConflict
	}
	if record.State == SnajpagentTeamAccepted || record.State == SnajpagentTeamRefused {
		return checkedReportResult(ctx, admission.SnajpagentTeamLease, record)
	}
	dispatch := false
	if record.State == SnajpagentTeamReserved {
		if admission.TurnID != record.TurnID {
			return record.reportResult(), ErrSnajpagentTeamHeld
		}
		next := record
		next.State = SnajpagentTeamInputIssued
		if err := d.updateReport(ctx, admission.SnajpagentTeamLease, record, next); err != nil {
			return record.reportResult(), err
		}
		record, dispatch = next, true
	} else if record.State != SnajpagentTeamInputIssued && record.State != SnajpagentTeamPending && record.State != SnajpagentTeamUnknown {
		return record.reportResult(), ErrSnajpagentTeamConflict
	}
	return d.reportTurn(ctx, admission, record, dispatch)
}

func reportAssignmentAdmission(current SnajpagentTeamReportAdmission) (SnajpagentTeamReportAdmission, error) {
	old := current.Predecessors
	if old == nil {
		return current, nil
	}
	if old.Member.SessionID != current.Member.Owner.SessionID || old.Member.InstanceID == current.Member.Owner.InstanceID ||
		old.Member.PID <= 0 || old.Member.StartTicks == 0 || !projectUUIDPattern.MatchString(old.Member.BootID) ||
		old.Lead.SessionID != current.Lead.Owner.SessionID || old.Lead.InstanceID == current.Lead.Owner.InstanceID {
		return SnajpagentTeamReportAdmission{}, ErrSnajpagentTeamHeld
	}
	current.Member.Owner.InstanceID, current.Member.Identity.Generation = old.Member.InstanceID, old.Member.InstanceID
	current.Lead.Owner.InstanceID, current.Lead.Identity.Generation = old.Lead.InstanceID, old.Lead.InstanceID
	current.LeadOwner, current.Predecessors = old.Lead, nil
	return current, validReportAdmission(current.Member, current)
}

func (d SnajpagentTeamDelivery) reserveReport(ctx context.Context, admission SnajpagentTeamReportAdmission, caller SnajpagentTeamCaller, request SnajpagentTeamReport, assignment snajpagentTeamAssignmentRecord) (snajpagentTeamReportRecord, error) {
	for range 8 {
		nativeID, err := d.allocateNativeID()
		if err != nil {
			return snajpagentTeamReportRecord{}, err
		}
		record := snajpagentTeamReportRecord{Schema: 1, Session: assignment.Session, Member: caller,
			Lead: admission.Lead, LeadOwner: admission.LeadOwner, LeadDotdir: admission.LeadDotdir, LeadExecutable: admission.LeadExecutable,
			LeadCgroup: admission.LeadCgroup, TurnID: admission.TurnID, MessageID: request.MessageID,
			NativeID: nativeID, AssignmentID: request.AssignmentID,
			Wire: teamAssignmentEnvelope(caller.Member, "lead", request.Text), State: SnajpagentTeamReserved}
		if err := admission.check(ctx); err != nil {
			return snajpagentTeamReportRecord{}, err
		}
		reserved, err := d.Records.ReserveReport(ctx, record)
		if err == nil {
			return reserved, nil
		}
		current, found, readErr := d.Records.Report(ctx, assignment.Session, caller.Member, request.MessageID)
		if readErr == nil && found {
			return current, nil
		}
		if !errors.Is(err, errSnajpagentTeamIDCollision) {
			if readErr != nil {
				return snajpagentTeamReportRecord{}, errors.Join(err, readErr)
			}
			return snajpagentTeamReportRecord{}, err
		}
	}
	return snajpagentTeamReportRecord{}, ErrSnajpagentTeamConflict
}

func (d SnajpagentTeamDelivery) reportTurn(ctx context.Context, admission SnajpagentTeamReportAdmission, record snajpagentTeamReportRecord, dispatch bool) (SnajpagentTeamReportResult, error) {
	connect := d.connectView
	if connect == nil {
		connect = ownerlaunch.ConnectView
	}
	client, peerCheck, err := connect(ctx, record.LeadDotdir, record.LeadExecutable, record.LeadOwner, record.LeadCgroup)
	if err != nil {
		return record.reportResult(), err
	}
	defer client.Close()
	check := combineSnajpagentTeamChecks(admission.SnajpagentTeamLease, peerCheck)
	if err := check(ctx); err != nil {
		return record.reportResult(), err
	}
	target := sessionview.TurnRequest{Owner: record.Lead.Owner, RequestID: record.NativeID, TurnID: record.TurnID}
	prior, next := record, record
	var proofErr error
	if dispatch {
		if !client.Supports("control") || !client.Supports(string(sessionview.TurnSteer)) || !client.Supports("receipts") {
			return record.reportResult(), sessionview.ErrUnsupported
		}
		controller, acquireErr := client.AcquireController(ctx)
		if checkErr := check(ctx); checkErr != nil {
			return record.reportResult(), errors.Join(checkErr, acquireErr)
		}
		if acquireErr != nil {
			return record.reportResult(), acquireErr
		}
		receipt, steerErr := client.Steer(ctx, controller, target, record.Wire)
		err = steerErr
		if checkErr := check(ctx); checkErr != nil {
			return record.reportResult(), errors.Join(checkErr, err)
		}
		next, proofErr = applyReportReceipt(next, receipt)
		if err == nil && receipt.Status == sessionview.Pending && proofErr == nil {
			if !reflect.DeepEqual(next, prior) {
				if checkErr := check(ctx); checkErr != nil {
					return SnajpagentTeamReportResult{}, checkErr
				}
				if updateErr := d.Records.UpdateReport(ctx, prior, next); updateErr != nil {
					return record.reportResult(), updateErr
				}
				prior, record = next, next
				if checkErr := check(ctx); checkErr != nil {
					return SnajpagentTeamReportResult{}, checkErr
				}
			}
			terminal, awaitErr := client.AwaitTurnReceipt(ctx, target, sessionview.TurnSteer)
			err = awaitErr
			if checkErr := check(ctx); checkErr != nil {
				return SnajpagentTeamReportResult{}, errors.Join(checkErr, err)
			}
			var terminalErr error
			next, terminalErr = applyReportReceipt(next, terminal)
			proofErr = errors.Join(proofErr, terminalErr)
		}
	} else {
		receipt, lookupErr := client.LookupTurnReceipt(ctx, target, sessionview.TurnSteer)
		err = lookupErr
		next, proofErr = applyReportReceipt(next, receipt)
	}
	if checkErr := check(ctx); checkErr != nil {
		if err != nil {
			return record.reportResult(), errors.Join(err, checkErr)
		}
		return record.reportResult(), checkErr
	}
	if !reflect.DeepEqual(next, prior) {
		if updateErr := d.Records.UpdateReport(ctx, prior, next); updateErr != nil {
			if err != nil {
				return record.reportResult(), errors.Join(err, updateErr)
			}
			return record.reportResult(), updateErr
		}
		record = next
	}
	if proofErr != nil {
		if err != nil {
			return record.reportResult(), errors.Join(err, proofErr)
		}
		return record.reportResult(), proofErr
	}
	return record.reportResult(), err
}

func (a SnajpagentTeamLease) check(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if a.Check == nil || a.Release == nil {
		return ErrSnajpagentTeamUnavailable
	}
	if err := a.Check(ctx); err != nil {
		return err
	}
	return ctx.Err()
}

func combineSnajpagentTeamChecks(lease SnajpagentTeamLease, peer func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := lease.check(ctx); err != nil {
			return err
		}
		if peer == nil {
			return ErrSnajpagentTeamUnavailable
		}
		return peer(ctx)
	}
}

func checkedAssignmentResult(ctx context.Context, lease SnajpagentTeamLease, record snajpagentTeamAssignmentRecord) (SnajpagentTeamAssignmentResult, error) {
	if err := lease.check(ctx); err != nil {
		return SnajpagentTeamAssignmentResult{}, err
	}
	return record.assignmentResult(), nil
}

func checkedReportResult(ctx context.Context, lease SnajpagentTeamLease, record snajpagentTeamReportRecord) (SnajpagentTeamReportResult, error) {
	if err := lease.check(ctx); err != nil {
		return SnajpagentTeamReportResult{}, err
	}
	return record.reportResult(), nil
}

func (d SnajpagentTeamDelivery) updateAssignment(ctx context.Context, lease SnajpagentTeamLease, prior, next snajpagentTeamAssignmentRecord) error {
	if err := lease.check(ctx); err != nil {
		return err
	}
	return d.Records.UpdateAssignment(ctx, prior, next)
}

func (d SnajpagentTeamDelivery) updateReport(ctx context.Context, lease SnajpagentTeamLease, prior, next snajpagentTeamReportRecord) error {
	if err := lease.check(ctx); err != nil {
		return err
	}
	return d.Records.UpdateReport(ctx, prior, next)
}

func (d SnajpagentTeamDelivery) allocateNativeID() (string, error) {
	generate := d.newNativeID
	if generate == nil {
		generate = randomSnajpagentTeamID
	}
	for range 8 {
		id, err := generate()
		if err != nil {
			return "", err
		}
		if !lowerHexTeam(id, 32) {
			return "", ErrSnajpagentTeamPolicy
		}
		return id, nil
	}
	return "", ErrSnajpagentTeamConflict
}

func randomSnajpagentTeamID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func validAssignmentAdmission(caller SnajpagentTeamCaller, request SnajpagentTeamAssignment, a SnajpagentTeamAssignmentAdmission) error {
	m := a.Member
	wire := supervisor.WorkerWireRequest{Version: supervisor.MemberWorkerWireVersion,
		Operation: supervisor.WorkerWireInspect, Host: a.WorkerHost, Worker: a.Worker}
	_, wireErr := wire.Encode()
	if a.Lead != caller || !validSnajpagentTeamCaller(a.Lead) || m.Session != caller.Session ||
		m.Member != request.To || m.Member == "lead" || !snajpagentTeamMember.MatchString(m.Member) ||
		!lowerHexTeam(m.Incarnation, 64) || !scalarTeam(m.ScopeKey, 4096) || !absoluteTeam(m.Directory) ||
		!absoluteTeam(m.Executable) || !absoluteTeam(m.Cgroup) || m.Cgroup == "/" ||
		!projectUUIDPattern.MatchString(a.AddID) || a.Worker.Member != m.Member || a.Worker.AddID != a.AddID ||
		a.Worker.MemberIncarnation != m.Incarnation || !projectUUIDPattern.MatchString(a.Worker.RequestID) || !lowerHexTeam(a.Worker.Digest, 64) || wireErr != nil ||
		a.Ready == nil || a.Check == nil || a.Release == nil {
		return ErrSnajpagentTeamPolicy
	}
	return nil
}

func validReportAdmission(caller SnajpagentTeamCaller, a SnajpagentTeamReportAdmission) error {
	if a.Member != caller || !validSnajpagentTeamCaller(a.Member) || !validSnajpagentTeamCaller(a.Lead) ||
		a.Lead.Member != "lead" || a.Lead.Session != caller.Session ||
		a.LeadOwner.SessionID != a.Lead.Owner.SessionID || a.LeadOwner.InstanceID != a.Lead.Owner.InstanceID ||
		a.LeadOwner.PID <= 0 || a.LeadOwner.StartTicks == 0 || !projectUUIDPattern.MatchString(a.LeadOwner.BootID) ||
		!absoluteTeam(a.LeadDotdir) || !absoluteTeam(a.LeadExecutable) || !absoluteTeam(a.LeadCgroup) || a.LeadCgroup == "/" ||
		(a.TurnID != "" && !lowerHexTeam(a.TurnID, 32)) ||
		a.Check == nil || a.Release == nil {
		return ErrSnajpagentTeamPolicy
	}
	return nil
}

func validSnajpagentTeamCaller(c SnajpagentTeamCaller) bool {
	i := c.Identity
	return validSnajpagentTeamSession(c.Session) && snajpagentTeamMember.MatchString(c.Member) &&
		lowerHexTeam(c.Incarnation, 64) && i.BackendID == "snajpagent" && scalarTeam(i.ScopeKey, 4096) &&
		lowerHexTeam(i.ConversationID, 32) && absoluteTeam(i.Directory) && lowerHexTeam(i.Generation, 32) &&
		c.Owner.SessionID == i.ConversationID && c.Owner.InstanceID == i.Generation
}

func validSnajpagentTeamSession(s agentbackend.SessionRef) bool {
	return absoluteTeam(s.Workspace) && session.ValidSlug(s.Slug) && lowerHexTeam(s.Incarnation, 64)
}

func validSnajpagentTeamMessage(id, to, text string) bool {
	return messageIDPattern.MatchString(id) && snajpagentTeamMember.MatchString(to) &&
		len(text) <= 20_000 && utf8.ValidString(text) && strings.TrimSpace(text) != "" && !strings.ContainsRune(text, 0)
}

func scalarTeam(value string, limit int) bool {
	return value != "" && len(value) <= limit && utf8.ValidString(value) && strings.TrimSpace(value) == value &&
		!strings.ContainsFunc(value, unicode.IsControl)
}

func absoluteTeam(value string) bool {
	return scalarTeam(value, 4096) && filepath.IsAbs(value) && filepath.Clean(value) == value && value != "/"
}

func lowerHexTeam(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for i := range len(value) {
		if ch := value[i]; !(ch >= '0' && ch <= '9') && !(ch >= 'a' && ch <= 'f') {
			return false
		}
	}
	return true
}

func sameAssignment(r snajpagentTeamAssignmentRecord, a SnajpagentTeamAssignmentAdmission, request SnajpagentTeamAssignment) bool {
	return r.Schema == 1 && r.Session == a.Member.Session && r.Lead == a.Lead && r.AddID == a.AddID &&
		r.Member == a.Member && r.WorkerHost == a.WorkerHost && r.WorkerRef == a.Worker && r.MessageID == request.MessageID &&
		r.Wire == teamAssignmentEnvelope("lead", request.To, request.Text) &&
		(r.FirstInputID != "") == (a.Stage != nil) && validAssignmentBinding(r)
}

func validAssignmentBinding(r snajpagentTeamAssignmentRecord) bool {
	if r.FirstInputID != "" && (r.FirstInputID != snajpagentFirstAssignmentID(r.Member, r.AddID, r.MessageID) ||
		r.NativeID != "" && r.NativeID != r.FirstInputID) {
		return false
	}
	if r.NativeID == "" {
		return r.Owner == (ownerlaunch.Owner{}) && r.Identity == (backend.Identity{})
	}
	return lowerHexTeam(r.NativeID, 32) && r.Worker != nil && r.Worker.State == supervisor.WorkerReady &&
		r.Owner == r.Worker.Owner && r.Identity == (backend.Identity{BackendID: "snajpagent", ScopeKey: r.Member.ScopeKey,
		ConversationID: r.Owner.SessionID, Directory: r.Member.Directory, Generation: r.Owner.InstanceID})
}

func snajpagentFirstAssignmentID(member SnajpagentTeamMemberRoute, addID, messageID string) string {
	// The participating identity fields are validated scalars, without NUL.
	key := strings.Join([]string{"snajpagent-team-first-assignment-v1", member.Session.Workspace,
		member.Session.Slug, member.Session.Incarnation, member.Member, member.Incarnation, addID, messageID}, "\x00")
	digest := sha256.Sum256([]byte(key))
	return hex.EncodeToString(digest[:16])
}

func snajpagentFirstAssignmentCommitment(id, wire string) string {
	digest := sha256.Sum256([]byte(wire))
	commitment := sha256.Sum256([]byte(id + hex.EncodeToString(digest[:])))
	return hex.EncodeToString(commitment[:])
}

func sameReport(r snajpagentTeamReportRecord, a SnajpagentTeamReportAdmission, caller SnajpagentTeamCaller, request SnajpagentTeamReport) bool {
	return r.Schema == 1 && r.Session == caller.Session && r.Member == caller && r.Lead == a.Lead &&
		r.LeadOwner == a.LeadOwner && r.LeadDotdir == a.LeadDotdir && r.LeadExecutable == a.LeadExecutable &&
		r.LeadCgroup == a.LeadCgroup && r.MessageID == request.MessageID && r.AssignmentID == request.AssignmentID &&
		r.Wire == teamAssignmentEnvelope(caller.Member, "lead", request.Text) && lowerHexTeam(r.NativeID, 32)
}

func applyWorkerReply(record snajpagentTeamAssignmentRecord, reply supervisor.WorkerWireReply, request supervisor.WorkerWireRequest) (snajpagentTeamAssignmentRecord, error) {
	data, err := json.Marshal(reply)
	if err != nil {
		record.State = SnajpagentTeamUnknown
		return record, ErrSnajpagentTeamConflict
	}
	verified, err := supervisor.DecodeWorkerReply(append(data, '\n'), request)
	if err != nil {
		record.State = SnajpagentTeamUnknown
		return record, ErrSnajpagentTeamConflict
	}
	reply = verified
	if reply.Receipt != nil && reply.Receipt.RequestID != record.WorkerRef.RequestID {
		record.State = SnajpagentTeamUnknown
		return record, ErrSnajpagentTeamConflict
	}
	switch reply.Outcome {
	case supervisor.WorkerFound:
		if reply.Receipt == nil {
			record.State = SnajpagentTeamUnknown
			return record, ErrSnajpagentTeamConflict
		}
		receipt := *reply.Receipt
		switch receipt.State {
		case supervisor.WorkerReady:
			if receipt.PreviousOwner != (ownerlaunch.Owner{}) || !lowerHexTeam(receipt.Owner.SessionID, 32) ||
				!lowerHexTeam(receipt.Owner.InstanceID, 32) || receipt.Owner.PID <= 0 || receipt.Owner.StartTicks == 0 ||
				receipt.Owner.BootID != record.WorkerHost.BootID ||
				receipt.Owner.SessionID == record.Lead.Owner.SessionID || receipt.Owner.InstanceID == record.Lead.Owner.InstanceID {
				record.State = SnajpagentTeamUnknown
				return record, ErrSnajpagentTeamConflict
			}
			record.Worker, record.State = &receipt, SnajpagentTeamWorkerProved
			return record, nil
		case supervisor.WorkerRefused:
			record.Worker, record.State = &receipt, SnajpagentTeamRefused
			return record, nil
		case supervisor.WorkerPending:
			return retainWorkerObservation(record, &receipt, SnajpagentTeamPending), nil
		case supervisor.WorkerUnknown:
			return retainWorkerObservation(record, &receipt, SnajpagentTeamUnknown), nil
		default:
			record.State = SnajpagentTeamUnknown
			return record, ErrSnajpagentTeamConflict
		}
	case supervisor.WorkerHeld:
		if reply.Receipt != nil {
			receipt := *reply.Receipt
			switch receipt.State {
			case supervisor.WorkerRefused:
				record.Worker, record.State = &receipt, SnajpagentTeamRefused
			case supervisor.WorkerPending:
				record = retainWorkerObservation(record, &receipt, SnajpagentTeamPending)
			case supervisor.WorkerUnknown:
				record = retainWorkerObservation(record, &receipt, SnajpagentTeamUnknown)
			default:
				record.State = SnajpagentTeamUnknown
				return record, ErrSnajpagentTeamConflict
			}
			return record, nil
		}
		return retainWorkerObservation(record, nil, SnajpagentTeamUnknown), nil
	case supervisor.WorkerMissing:
		if request.Operation == supervisor.WorkerWireStart || reply.Receipt != nil {
			record.State = SnajpagentTeamUnknown
			return record, ErrSnajpagentTeamConflict
		}
		return retainWorkerObservation(record, nil, SnajpagentTeamUnknown), nil
	case supervisor.WorkerConflict, supervisor.WorkerRejected:
		return retainWorkerObservation(record, nil, SnajpagentTeamUnknown), nil
	default:
		record.State = SnajpagentTeamUnknown
		return record, ErrSnajpagentTeamConflict
	}
}

func retainWorkerObservation(record snajpagentTeamAssignmentRecord, receipt *supervisor.WorkerReceipt, state SnajpagentTeamState) snajpagentTeamAssignmentRecord {
	if receipt == nil {
		return record
	}
	if record.Worker != nil && record.Worker.State == supervisor.WorkerPending &&
		receipt.State == supervisor.WorkerUnknown {
		record.State = SnajpagentTeamPending
		return record
	}
	copy := *receipt
	record.Worker = &copy
	record.State = state
	return record
}

func (r snajpagentTeamAssignmentRecord) bindInput() (*inputadapter.Adapter, backend.Identity, error) {
	if r.Worker == nil || r.Worker.State != supervisor.WorkerReady || r.Owner != r.Worker.Owner ||
		r.Identity.BackendID != "snajpagent" || r.Identity.ScopeKey != r.Member.ScopeKey ||
		r.Identity.ConversationID != r.Owner.SessionID || r.Identity.Directory != r.Member.Directory ||
		r.Identity.Generation != r.Owner.InstanceID || !lowerHexTeam(r.NativeID, 32) {
		return nil, backend.Identity{}, ErrSnajpagentTeamConflict
	}
	identity := r.Identity
	socket := filepath.Join(r.Member.Directory, "sessions", r.Owner.SessionID, "view.sock")
	adapter, err := inputadapter.Bind(inputadapter.Target{Identity: identity, OwnerInstance: r.Owner.InstanceID, SocketPath: socket},
		inputadapter.Attempt{Identity: identity, OwnerInstance: r.Owner.InstanceID,
			Request: backend.SendRequest{ClientUserMessageID: r.NativeID, Message: r.Wire}})
	return adapter, identity, err
}

func applyInputResult(record snajpagentTeamAssignmentRecord, result inputadapter.Result) (snajpagentTeamAssignmentRecord, error) {
	receipt := result.Native
	state, proofErr := projectInputResult(record.NativeID, result)
	if record.Receipt == nil && receipt.RequestID == "" {
		return record, proofErr
	}
	if record.Receipt != nil {
		prior := *record.Receipt
		if prior.RequestID != record.NativeID {
			return record, ErrSnajpagentTeamConflict
		}
		unexpected := errors.Is(proofErr, inputadapter.ErrUnexpectedAdmission) &&
			receipt.RequestID == record.NativeID && receipt.Status == sessionview.Committed &&
			(receipt.Event == "future_turn_queued" || receipt.Event == "steering_added") && receipt.Sequence > 0
		if proofErr != nil && !unexpected {
			return record, proofErr
		}
		if receipt.RequestID == "" || receipt.Status == sessionview.Unknown || receipt.Status == "" {
			return record, nil
		}
		if reflect.DeepEqual(prior, receipt) {
			return record, proofErr
		}
		if prior.Status != sessionview.Pending && prior.Status != sessionview.Unknown {
			return record, ErrSnajpagentTeamConflict
		}
	}
	if receipt.RequestID == record.NativeID {
		copy := receipt
		record.Receipt = &copy
	}
	record.State = state
	return record, proofErr
}

func projectInputResult(nativeID string, result inputadapter.Result) (SnajpagentTeamState, error) {
	receipt := result.Native
	if receipt.RequestID == "" {
		return SnajpagentTeamUnknown, nil
	}
	if receipt.RequestID != nativeID {
		return SnajpagentTeamUnknown, ErrSnajpagentTeamConflict
	}
	switch receipt.Status {
	case sessionview.Committed:
		if receipt.Event != "input_received" || receipt.Sequence == 0 || result.Outcome != backend.Accepted || result.Receipt.ClientUserMessageID != nativeID || result.Receipt.Steered {
			return SnajpagentTeamUnknown, inputadapter.ErrUnexpectedAdmission
		}
		return SnajpagentTeamAccepted, nil
	case sessionview.Pending:
		return SnajpagentTeamPending, nil
	case sessionview.Rejected, sessionview.Discarded:
		return SnajpagentTeamRefused, nil
	case sessionview.Unknown, "":
		return SnajpagentTeamUnknown, nil
	default:
		return SnajpagentTeamUnknown, ErrSnajpagentTeamConflict
	}
}

func applyReportReceipt(record snajpagentTeamReportRecord, receipt sessionview.TurnReceipt) (snajpagentTeamReportRecord, error) {
	state, proofErr := projectReportReceipt(record, receipt)
	if record.Receipt == nil && receipt.Receipt.RequestID == "" {
		return record, proofErr
	}
	if record.Receipt != nil {
		prior := *record.Receipt
		if !sameReportReceiptIdentity(record, prior) {
			return record, ErrSnajpagentTeamConflict
		}
		if proofErr != nil {
			return record, proofErr
		}
		if receipt.Status == sessionview.Unknown || receipt.Status == "" || reflect.DeepEqual(prior, receipt) {
			return record, nil
		}
		if prior.Status != sessionview.Pending && prior.Status != sessionview.Unknown {
			return record, ErrSnajpagentTeamConflict
		}
	}
	if sameReportReceiptIdentity(record, receipt) {
		copy := receipt
		record.Receipt = &copy
	}
	record.State = state
	return record, proofErr
}

func projectReportReceipt(record snajpagentTeamReportRecord, receipt sessionview.TurnReceipt) (SnajpagentTeamState, error) {
	if receipt.Request.RequestID == "" {
		return SnajpagentTeamUnknown, nil
	}
	if !sameReportReceiptIdentity(record, receipt) {
		return SnajpagentTeamUnknown, ErrSnajpagentTeamConflict
	}
	switch receipt.Status {
	case sessionview.Committed:
		if receipt.Event != "steering_added" || receipt.Sequence == 0 {
			return SnajpagentTeamUnknown, ErrSnajpagentTeamConflict
		}
		return SnajpagentTeamAccepted, nil
	case sessionview.Pending:
		return SnajpagentTeamPending, nil
	case sessionview.Rejected:
		return SnajpagentTeamRefused, nil
	case sessionview.Unknown, "":
		return SnajpagentTeamUnknown, nil
	default:
		return SnajpagentTeamUnknown, ErrSnajpagentTeamConflict
	}
}

func sameReportReceiptIdentity(record snajpagentTeamReportRecord, receipt sessionview.TurnReceipt) bool {
	want := sessionview.TurnRequest{Owner: record.Lead.Owner, RequestID: record.NativeID, TurnID: record.TurnID}
	return receipt.Request == want && receipt.Operation == sessionview.TurnSteer && receipt.RequestID == record.NativeID
}

func assignmentCaller(record snajpagentTeamAssignmentRecord, caller SnajpagentTeamCaller) bool {
	if record.Worker == nil || record.Owner != record.Worker.Owner {
		return false
	}
	want := SnajpagentTeamCaller{Session: record.Member.Session, Member: record.Member.Member,
		Incarnation: record.Member.Incarnation,
		Identity:    record.Identity,
		Owner:       sessionview.Identity{SessionID: record.Owner.SessionID, InstanceID: record.Owner.InstanceID}}
	return caller == want
}

func (r snajpagentTeamAssignmentRecord) assignmentResult() SnajpagentTeamAssignmentResult {
	result := SnajpagentTeamAssignmentResult{State: r.State, MessageID: r.MessageID, NativeID: r.NativeID, Ready: r.Ready}
	if r.Worker != nil {
		copy := *r.Worker
		result.Worker = &copy
	}
	if r.Receipt != nil {
		copy := *r.Receipt
		result.Receipt = &copy
	}
	return result
}

func (r snajpagentTeamReportRecord) reportResult() SnajpagentTeamReportResult {
	result := SnajpagentTeamReportResult{State: r.State, MessageID: r.MessageID, NativeID: r.NativeID, AssignmentID: r.AssignmentID}
	if r.Receipt != nil {
		copy := *r.Receipt
		result.Receipt = &copy
	}
	return result
}
