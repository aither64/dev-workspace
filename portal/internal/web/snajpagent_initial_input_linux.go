package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/inputadapter"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
	"golang.org/x/sys/unix"
)

// The endpoint opens the exact original peer and returns its live custody
// check. The caller keeps this client for the whole dispatch or lookup.
type snajpagentInitialInputEndpoint func(context.Context, sessionlaunch.InitialInputRef, string) (*sessionview.Client, func(context.Context) error, error)

func dialSnajpagentInputFixture(ctx context.Context, socket string, ref sessionlaunch.InitialInputRef) (*sessionview.Client, func(context.Context) error, error) {
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || filepath.Base(socket) != "view.sock" {
		return nil, nil, agentbackend.ErrBindingConflict
	}
	client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: ref.Owner.SessionID, InstanceID: ref.Owner.InstanceID})
	return client, func(ctx context.Context) error { return ctx.Err() }, err
}

// The exclusive writer claims the exact original native ID before any submit.
// An issuance is not a native acknowledgement. It permits passive lookup after
// any uncertain outcome, including a crash before the submit went on the wire.
type snajpagentInitialInputIssuance struct {
	Schema       int                               `json:"schema"`
	ReceiptID    string                            `json:"receiptId"`
	Observation  snajpagentInitialInputObservation `json:"observation"`
	Owner        ownerlaunch.Owner                 `json:"owner"`
	Wire         string                            `json:"wire"`
	PrivateInput *sessionview.PrivateInput         `json:"privateInput,omitempty"`
}

func snajpagentRetainedInitialInputRef(progress sessionlaunch.Progress, receipt snajpagentCreationReceipt) sessionlaunch.InitialInputRef {
	return sessionlaunch.InitialInputRef{
		OperationID: receipt.Request.InitialInput.OperationID,
		Conversation: agentbackend.ConversationRef{
			Session: agentbackend.SessionRef{Workspace: progress.Binding.Workspace, Slug: progress.Binding.Slug, Incarnation: progress.Binding.SessionIncarnation},
			Backend: progress.Binding.Backend, Member: "lead", Incarnation: receipt.Snajpagent.LeadIncarnation, NativeID: progress.Lead.SessionID,
		},
		Owner: progress.Lead,
	}
}

func snajpagentInitialInputTarget(ref sessionlaunch.InitialInputRef) agentbackend.ExecutionHandle {
	return agentbackend.ExecutionHandle{Conversation: ref.Conversation, Generation: ref.Owner.InstanceID}
}

func (i snajpagentInitialInputIssuance) matches(receipt snajpagentCreationReceipt, binding session.BackendBinding, ref sessionlaunch.InitialInputRef) bool {
	input := receipt.Request.InitialInput
	if i.PrivateInput == nil {
		if input.PrivateInputSHA256 != "" {
			return false
		}
	} else if digest, err := i.PrivateInput.Digest(i.Wire); err != nil || digest != input.PrivateInputSHA256 || len(input.AttachmentIDs) == 0 {
		return false
	}
	return i.Schema == 1 && i.ReceiptID == receipt.ReceiptID &&
		ref.OperationID == receipt.Request.InitialInput.OperationID && i.Owner == ref.Owner &&
		ref.Conversation.NativeID == ref.Owner.SessionID && ref.Owner.PID > 0 && ref.Owner.StartTicks > 0 && ref.Owner.BootID != "" &&
		validCreationRequestText(i.Wire, session.MaxMessageBytes) && planDigest(i.Wire) == i.Observation.WireSHA256 &&
		receipt.matchesInitialInput(binding, snajpagentInitialInputTarget(ref), i.Observation)
}

func (i snajpagentInitialInputIssuance) bind(ref sessionlaunch.InitialInputRef) (*inputadapter.Adapter, backend.Identity, error) {
	conversation := ref.Conversation
	identity := backend.Identity{BackendID: snajpagentNewBackend,
		ScopeKey:       preparationDigest([]string{"snajpagent-new-input-v1", i.ReceiptID, conversation.Session.Workspace, conversation.Session.Slug, conversation.Session.Incarnation, conversation.Incarnation}),
		ConversationID: conversation.NativeID, Directory: conversation.Session.Workspace, Generation: ref.Owner.InstanceID,
	}
	var digest string
	if i.PrivateInput != nil {
		var err error
		digest, err = i.PrivateInput.Digest(i.Wire)
		if err != nil {
			return nil, identity, err
		}
	}
	adapter, err := inputadapter.Bind(inputadapter.Target{Identity: identity, OwnerInstance: ref.Owner.InstanceID},
		inputadapter.Attempt{Identity: identity, OwnerInstance: ref.Owner.InstanceID,
			Request:      backend.SendRequest{ClientUserMessageID: i.Observation.OperationID, Message: i.Wire},
			PrivateInput: i.PrivateInput, PrivateInputSHA256: digest})
	return adapter, identity, err
}

// The compound filename is outside the single-slug receipt enumeration. It
// is opened only by the explicit candidate input owner.
func (s *Server) snajpagentInitialInputPath(receipt snajpagentCreationReceipt) string {
	return filepath.Join(s.creationDirectory(), snajpagentInitialInputName(receipt))
}

func snajpagentInitialInputName(receipt snajpagentCreationReceipt) string {
	return receipt.Request.Slug + "." + receipt.ReceiptID + ".initial-input.json"
}

func (s *Server) readSnajpagentInitialInput(receipt snajpagentCreationReceipt) (snajpagentInitialInputIssuance, error) {
	file, err := os.OpenFile(s.snajpagentInitialInputPath(receipt), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return snajpagentInitialInputIssuance{}, err
	}
	defer file.Close()
	return decodeSnajpagentInitialInput(file)
}

func decodeSnajpagentInitialInput(file *os.File) (snajpagentInitialInputIssuance, error) {
	var issuance snajpagentInitialInputIssuance
	raw, err := readSnajpagentPrivateRecord(file, maxCreationReceiptBytes)
	if err != nil {
		return issuance, err
	}
	if err := json.Unmarshal(raw, &issuance); err != nil {
		return issuance, err
	}
	canonical, err := json.Marshal(issuance)
	if err != nil || !bytes.Equal(raw, canonical) {
		return issuance, errors.New("invalid snajpagent initial input issuance")
	}
	return issuance, nil
}

func readSnajpagentPrivateRecord(file *os.File, limit int64) ([]byte, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat, owned := info.Sys().(*syscall.Stat_t)
	if !owned || stat.Uid != uint32(os.Geteuid()) || !info.Mode().IsRegular() ||
		info.Mode().Perm() != 0600 || info.Size() > limit {
		return nil, errors.New("snajpagent record must be bounded and private")
	}
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, errors.New("snajpagent record exceeds bounds")
	}
	return raw, nil
}

type snajpagentInitialInputPreflight func(context.Context, sessionlaunch.Spec, sessionlaunch.Progress, snajpagentInitialInputIssuance) (check func() error, release func(), err error)

// dispatchSnajpagentInitialInput is the standalone unpaired Submit path. The trusted
// caller passes the originally authorized rendered wire, and its private
// native operation ID is allocated exclusively to this issuance on this lead.
// A retained or uncertain claim can never dispatch again.
func (s *Server) dispatchSnajpagentInitialInput(ctx context.Context, receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, host sessionlaunch.Host, worker sessionlaunch.Worker, wire string, endpoint snajpagentInitialInputEndpoint) error {
	_, err := s.withSnajpagentCreationController(ctx, receipt, spec, host, worker, func(ctx context.Context, controller *sessionlaunch.Controller) (sessionlaunch.Progress, error) {
		progress, _, issuance, err := s.inspectSnajpagentNewInput(controller, spec, receipt)
		if err != nil {
			return progress, err
		}
		if issuance != nil {
			return progress, sessionlaunch.ErrHeld
		}
		action := s.snajpagentActionController(controller, receipt, nil, nil)
		return progress, s.dispatchSnajpagentInitialInputLocked(ctx, &action, receipt, spec, progress, wire, endpoint, nil, nil)
	})
	return err
}

func (s *Server) dispatchSnajpagentInitialInputLocked(ctx context.Context, controller *sessionlaunch.Controller, receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, progress sessionlaunch.Progress, wire string, endpoint snajpagentInitialInputEndpoint, preflight snajpagentInitialInputPreflight, pin *SnajpagentEnrollmentPin, fileProof ...*uploads.UploadClaimProof) error {
	if endpoint == nil {
		return sessionlaunch.ErrHeld
	}
	input := receipt.Request.InitialInput
	if !validCreationRequestText(wire, session.MaxMessageBytes) || planDigest(wire) != input.WireSHA256 {
		return sessionlaunch.ErrConflict
	}
	var files *uploads.UploadClaimProof
	var private *sessionview.PrivateInput
	if len(input.AttachmentIDs) != 0 {
		if len(fileProof) != 1 || fileProof[0] == nil || len(fileProof[0].Files) != len(input.AttachmentIDs) {
			return sessionlaunch.ErrHeld
		}
		files = fileProof[0]
		var digest string
		var err error
		private, digest, err = snajpagentAttachmentProjection(wire, files.Projection)
		if err != nil || digest != input.PrivateInputSHA256 {
			return errors.Join(sessionlaunch.ErrHeld, err)
		}
	}
	if progress.Phase != sessionlaunch.LeadProved || progress.Binding.State != "creating" || progress.Binding.Revision != 2 {
		return sessionlaunch.ErrHeld
	}
	if pin == nil && (spec.Worker.AllowPrimarySelection || s.installedSnajpagentNeedsEnrollment(receipt)) {
		return sessionlaunch.ErrHeld
	}
	ref := snajpagentRetainedInitialInputRef(progress, receipt)
	issuance := snajpagentInitialInputIssuance{Schema: 1, ReceiptID: receipt.ReceiptID, Owner: ref.Owner, Wire: wire, PrivateInput: private,
		Observation: snajpagentInitialInputObservation{Target: snajpagentInitialInputTarget(ref),
			BrowserID: input.BrowserID, OperationID: input.OperationID, PayloadDigest: input.PayloadDigest, WireSHA256: input.WireSHA256},
	}
	if !issuance.matches(receipt, progress.Binding, ref) {
		return sessionlaunch.ErrConflict
	}
	if retained, err := s.readSnajpagentInitialInput(receipt); !errors.Is(err, os.ErrNotExist) {
		if err != nil || !reflect.DeepEqual(retained, issuance) {
			return sessionlaunch.ErrConflict
		}
		return sessionlaunch.ErrHeld
	}
	mode := s.snajpagentGatewayTurns()
	var checkClaims func() error
	var releaseClaims func()
	if mode != "" {
		if mode != GatewayTurnsWrite || preflight == nil {
			return sessionlaunch.ErrHeld
		}
		var err error
		checkClaims, releaseClaims, err = preflight(ctx, spec, progress, issuance)
		if err != nil {
			return err
		}
		defer func() {
			if releaseClaims != nil {
				releaseClaims()
			}
		}()
	}
	adapter, identity, err := issuance.bind(ref)
	if err != nil {
		return err
	}
	if err := controller.Admit(ctx, ref.Conversation.Session, receipt.ReceiptID); err != nil {
		return err
	}
	client, live, err := endpoint(ctx, ref, progress.Observed.ControlGroup)
	if err != nil {
		return err
	}
	if client == nil {
		return sessionlaunch.ErrHeld
	}
	defer client.Close()
	if live == nil {
		return sessionlaunch.ErrHeld
	}
	recheck := func(ctx context.Context) error {
		if err := controller.Admit(ctx, ref.Conversation.Session, receipt.ReceiptID); err != nil {
			return err
		}
		return live(ctx)
	}
	if err := recheck(ctx); err != nil {
		return err
	}
	if controller.RequireInstalledStartAdmission || mode == GatewayTurnsWrite || pin != nil {
		if err := s.observeInstalledSnajpagentInput(ctx, client, receipt, spec.Worker.AllowPrimarySelection, pin); err != nil {
			return err
		}
		if err := recheck(ctx); err != nil {
			return err
		}
	}
	checkFiles := func(ctx context.Context) error {
		if err := s.checkSnajpagentNewUpload(ctx, spec.Descriptor.AppStorePath); err != nil {
			return err
		}
		if err := checkSnajpagentAttachmentVisibility(ctx, ref.Owner, files, live); err != nil {
			return err
		}
		return recheck(ctx)
	}
	if files != nil {
		if err := checkFiles(ctx); err != nil {
			return err
		}
	}
	data, err := json.Marshal(issuance)
	if err != nil {
		return err
	}
	if pin != nil {
		if err := recheck(ctx); err != nil {
			return err
		}
	}
	if checkClaims != nil {
		if err := checkClaims(); err != nil {
			return err
		}
	}
	if err := publishSnajpagentPrivateFileWithSync(s.snajpagentInitialInputPath(receipt), data, s.syncPreparationDirectory); err != nil {
		return fmt.Errorf("%w: cannot confirm initial input issuance: %w", sessionlaunch.ErrHeld, err)
	}
	if releaseClaims != nil {
		releaseClaims()
		releaseClaims = nil
	}
	checkFrame := recheck
	if files != nil {
		// Its first check precedes control, and the second precedes Submit.
		// After that cut, original receipt observation needs no payload.
		checks := 0
		checkFrame = func(ctx context.Context) error {
			checks++
			if checks == 2 {
				return checkFiles(ctx)
			}
			return recheck(ctx)
		}
	}
	result, err := adapter.DispatchClient(ctx, identity, client, checkFrame)
	if err != nil {
		return fmt.Errorf("%w: initial input admission: %w", sessionlaunch.ErrHeld, err)
	}
	if !snajpagentCommittedInput(result.Native, ref.OperationID) {
		return sessionlaunch.ErrHeld
	}
	return nil
}

func snajpagentCommittedInput(native sessionview.Receipt, operationID string) bool {
	return native.RequestID == operationID && native.Status == sessionview.Committed && native.Event == "input_received" && native.Sequence > 0
}

// A retained worker must attest its open directory before dependent work.
// This passive peer remains checked while the operation uses its proof.
func openSnajpagentEnrollmentPeer(ctx context.Context, receipt snajpagentCreationReceipt, progress sessionlaunch.Progress, endpoint snajpagentInitialInputEndpoint, pin *SnajpagentEnrollmentPin) (*sessionview.Client, func(context.Context) error, error) {
	if endpoint == nil {
		return nil, nil, sessionlaunch.ErrHeld
	}
	observation, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	ref := snajpagentRetainedInitialInputRef(progress, receipt)
	client, live, err := endpoint(observation, ref, progress.Observed.ControlGroup)
	if err != nil {
		return nil, nil, err
	}
	if client == nil {
		return nil, nil, sessionlaunch.ErrHeld
	}
	if live == nil || client.Identity() != (sessionview.Identity{SessionID: ref.Owner.SessionID, InstanceID: ref.Owner.InstanceID}) {
		client.Close()
		return nil, nil, sessionlaunch.ErrHeld
	}
	state, err := client.NextState(observation)
	if err != nil || !pin.matches(state) || live(observation) != nil || pin.Recheck(observation) != nil {
		client.Close()
		return nil, nil, errors.Join(sessionlaunch.ErrHeld, err)
	}
	return client, live, nil
}

// Read the first observation on the connection that will acquire control.
// The native commitment independently guards idle admission at the append.
func (s *Server) observeInstalledSnajpagentInput(ctx context.Context, client *sessionview.Client, receipt snajpagentCreationReceipt, selectable bool, pin *SnajpagentEnrollmentPin) error {
	if !client.Supports("control") || !client.Supports("submit") || !client.Supports("receipts") {
		return sessionlaunch.ErrHeld
	}
	observation, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	state, err := client.NextState(observation)
	request := receipt.Request
	if err != nil || !snajpagentGoalMarkerMatches(state, receipt.Snajpagent.GoalPolicyV1, selectable) ||
		state.Active || state.ActiveTurnID != "" ||
		state.ActiveGoals.Owner != client.Identity() || state.ActiveGoals.ActiveGoalCount != 0 ||
		state.Provider != string(request.Profile) || state.Model != request.Model || state.Effort != request.Effort {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	if receipt.Snajpagent.authBound() && pin == nil {
		return sessionlaunch.ErrHeld
	}
	if pin != nil {
		if !pin.matches(state) {
			return sessionlaunch.ErrHeld
		}
		if err := pin.sampleValid(ctx); err != nil {
			return err
		}
	}
	if receipt.Snajpagent.GoalPolicyV1 {
		saved, err := s.snajpagentGoalStore().Load(snajpagentGoalPreference(receipt, client.Identity().SessionID))
		if err != nil || !snajpagentGoalEffective(saved, request.AutomaticGoal, state.GoalPolicy) {
			return sessionlaunch.ErrHeld
		}
	}
	return nil
}

// Ready publication joins the private one-shot issuance to the original
// owner's passive receipt. A native ID-only reply alone proves no payload.
func (s *Server) reconcileSnajpagentInitialInput(ctx context.Context, receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, host sessionlaunch.Host, worker sessionlaunch.Worker, endpoint snajpagentInitialInputEndpoint) (sessionlaunch.Progress, error) {
	return s.withSnajpagentCreationController(ctx, receipt, spec, host, worker, func(ctx context.Context, controller *sessionlaunch.Controller) (sessionlaunch.Progress, error) {
		progress, err := controller.Inspect(spec)
		if err != nil {
			return progress, err
		}
		issuance, err := s.readSnajpagentInitialInput(receipt)
		if err != nil {
			return progress, fmt.Errorf("%w: original initial input issuance unavailable: %w", sessionlaunch.ErrHeld, err)
		}
		return reconcileSnajpagentInitialInputLocked(ctx, controller, receipt, spec, progress, issuance, endpoint)
	})
}

func reconcileSnajpagentInitialInputLocked(ctx context.Context, controller *sessionlaunch.Controller, receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, progress sessionlaunch.Progress, issuance snajpagentInitialInputIssuance, endpoint snajpagentInitialInputEndpoint) (sessionlaunch.Progress, error) {
	ref := snajpagentRetainedInitialInputRef(progress, receipt)
	if endpoint == nil || !issuance.matches(receipt, progress.Binding, ref) {
		return progress, sessionlaunch.ErrHeld
	}
	return publishSnajpagentReady(ctx, controller, receipt, spec, func(ctx context.Context, fresh sessionlaunch.InitialInputRef) (snajpagentObservedInput, error) {
		if fresh != ref {
			return snajpagentObservedInput{}, sessionlaunch.ErrHeld
		}
		adapter, identity, err := issuance.bind(fresh)
		if err != nil {
			return snajpagentObservedInput{}, err
		}
		client, live, err := endpoint(ctx, fresh, progress.Observed.ControlGroup)
		if err != nil {
			return snajpagentObservedInput{}, err
		}
		if client == nil {
			return snajpagentObservedInput{}, sessionlaunch.ErrHeld
		}
		defer client.Close()
		if live == nil {
			return snajpagentObservedInput{}, sessionlaunch.ErrHeld
		}
		if controller.RequireInstalledStartAdmission || receipt.Snajpagent.GoalPolicyV1 {
			// Issued recovery needs the original live owner and launch policy.
			// The input may already be active or complete.
			observationCtx, cancel := context.WithTimeout(ctx, time.Second)
			state, err := client.NextState(observationCtx)
			cancel()
			if err != nil || !snajpagentGoalMarkerMatches(state, receipt.Snajpagent.GoalPolicyV1, spec.Worker.AllowPrimarySelection) {
				return snajpagentObservedInput{}, errors.Join(sessionlaunch.ErrHeld, err)
			}
		}
		result, err := adapter.LookupClient(ctx, identity, client, func(ctx context.Context) error {
			if err := controller.Admit(ctx, ref.Conversation.Session, receipt.ReceiptID); err != nil {
				return err
			}
			return live(ctx)
		})
		if err != nil {
			return snajpagentObservedInput{}, err
		}
		return snajpagentObservedInput{Observation: issuance.Observation, Owner: issuance.Owner, Native: result.Native}, nil
	})
}
