package history

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

const goalObjectiveRequestBytes = 320

type goalObjectiveSelection struct {
	ID              string                 `json:"id"`
	GoalSetRevision uint64                 `json:"goal_set_revision"`
	Revision        uint64                 `json:"revision"`
	Status          sessionview.GoalStatus `json:"status"`
	Parent          *string                `json:"parent"`
	ReplacedBy      *string                `json:"replaced_by"`
}

type goalObjectiveRequest struct {
	publicDisplayRequest
	Selection goalObjectiveSelection `json:"goal_objective"`
	GoalField sessionview.GoalField  `json:"goal_field,omitempty"`
}

// ReadPublicGoalField reads one independently observed goal at the full cut.
// The caller qualifies the reader for optional fields and retains the original
// owner, field right and pin through publication.
func (p *HelperPool) ReadPublicGoalField(ctx context.Context, admission PublicDisplayAdmission,
	frozen sessionview.State, scope sessionview.GoalReadScope, row sessionview.GoalRow,
	field sessionview.GoalField, recheck func(context.Context) error,
) (*string, error) {
	var selector sessionview.GoalField
	switch field {
	case sessionview.GoalObjective:
	case sessionview.GoalBlocker, sessionview.GoalWaitFor:
		if row.Status != sessionview.GoalBlocked {
			return nil, ErrSourceLost
		}
		selector = field
	default:
		return nil, ErrSourceLost
	}
	if recheck == nil || frozen.Active != (admission.ActivePin != nil) ||
		frozen.ActiveGoals.Owner != scope.Owner || frozen.ActiveGoals.GoalSetRevision != scope.GoalSetRevision ||
		frozen.GoalPolicy != scope.Policy || !scope.Policy.Present() {
		return nil, ErrSourceLost
	}
	source, err := p.openPublicDisplaySource(admission, nil)
	if err != nil {
		return nil, err
	}
	helper := source.helper
	helper.member.objective = true
	helper.checkPagingPin = recheck
	snapshot, bound := helper.key.protected.source, helper.pagingBound
	if snapshot.Owner.SessionID != scope.Owner.SessionID || snapshot.Owner.InstanceID != scope.Owner.InstanceID ||
		bound != (Watermark{Sequence: frozen.Sequence, End: frozen.End, SHA256: frozen.SHA256}) {
		return nil, ErrSourceLost
	}
	req := goalObjectiveRequest{
		publicDisplayRequest: publicDisplayRequest{Watermark: helperWatermark(bound),
			Directory: protectedIdentity(snapshot.Directory), Journal: protectedIdentity(snapshot.Journal),
			Through: bound.Sequence, InputSHA: source.inputSHA256},
		Selection: goalObjectiveSelection{ID: row.ID, GoalSetRevision: scope.GoalSetRevision, Revision: row.Revision,
			Status: row.Status, Parent: row.Parent, ReplacedBy: row.ReplacedBy},
		GoalField: selector,
	}
	limit := helperRequestBytes + goalObjectiveRequestBytes
	if selector != "" {
		limit += len(`,"goal_field":""`) + len(selector)
	}
	return runHelper(ctx, helper, false, func(slot *helperSlot) (*string, error) {
		if admission.TimerWakes && slot.child.timerWakes {
			req.TimerWakes = 1
		}
		if source.managedPlain != nil && req.TimerWakes != 1 {
			return nil, ErrProtectedUnsupported
		}
		fields, err := slot.child.exchangeProtectedLimit(req, limit+int(req.TimerWakes)*timerWakesRequestBytes)
		if err != nil {
			return nil, err
		}
		return decodePublicGoalField(fields, scope.Owner.SessionID, req)
	})
}

func decodePublicGoalField(fields helperFields, session string, req goalObjectiveRequest) (*string, error) {
	var kind, owner string
	if fields.read("type", &kind) && (kind == "coverage_hold" || kind == "error") {
		return nil, protectedRefusal(fields, kind)
	}
	replyType, fieldKey := "protected_goal_objective", "objective"
	if req.GoalField != "" {
		replyType, fieldKey = "protected_goal_field", "value"
	}
	// The echo contains only ASCII identifiers, field names and decimal
	// counters, and the native helper echoes the parsed request in field order.
	echo, err := json.Marshal(req)
	bound, ok := readHelperWatermark(fields["page_watermark"])
	if kind != replyType || len(fields) != 5 ||
		!fields.read("session", &owner) || owner != session || err != nil ||
		!bytes.Equal(fields["request"], echo) || !ok || helperWatermark(bound) != req.Watermark {
		return nil, ErrSourceLost
	}
	if req.GoalField == sessionview.GoalWaitFor && bytes.Equal(fields[fieldKey], []byte("null")) {
		return nil, nil
	}
	var value string
	if !fields.read(fieldKey, &value) || len(value) == 0 || len(value) > helperTextBytes ||
		strings.ContainsRune(value, 0) {
		return nil, ErrSourceLost
	}
	return &value, nil
}
