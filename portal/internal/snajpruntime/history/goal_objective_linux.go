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
}

// ReadPublicGoalObjective reads one independently observed goal at the full
// cut. The caller retains the original owner, field right and pin through publication.
func (p *HelperPool) ReadPublicGoalObjective(ctx context.Context, admission PublicDisplayAdmission,
	frozen sessionview.State, scope sessionview.GoalReadScope, row sessionview.GoalRow,
	recheck func(context.Context) error,
) (string, error) {
	if recheck == nil || frozen.Active != (admission.ActivePin != nil) ||
		frozen.ActiveGoals.Owner != scope.Owner || frozen.ActiveGoals.GoalSetRevision != scope.GoalSetRevision ||
		frozen.GoalPolicy != scope.Policy || !scope.Policy.Present() {
		return "", ErrSourceLost
	}
	source, err := p.openPublicDisplaySource(admission, nil)
	if err != nil {
		return "", err
	}
	helper := source.helper
	helper.member.objective = true
	helper.checkPagingPin = recheck
	snapshot, bound := helper.key.protected.source, helper.pagingBound
	if snapshot.Owner.SessionID != scope.Owner.SessionID || snapshot.Owner.InstanceID != scope.Owner.InstanceID ||
		bound != (Watermark{Sequence: frozen.Sequence, End: frozen.End, SHA256: frozen.SHA256}) {
		return "", ErrSourceLost
	}
	req := goalObjectiveRequest{
		publicDisplayRequest: publicDisplayRequest{Watermark: helperWatermark(bound),
			Directory: protectedIdentity(snapshot.Directory), Journal: protectedIdentity(snapshot.Journal),
			Through: bound.Sequence, InputSHA: source.inputSHA256},
		Selection: goalObjectiveSelection{ID: row.ID, GoalSetRevision: scope.GoalSetRevision, Revision: row.Revision,
			Status: row.Status, Parent: row.Parent, ReplacedBy: row.ReplacedBy},
	}
	return runHelper(ctx, helper, false, func(slot *helperSlot) (string, error) {
		if admission.TimerWakes && slot.child.timerWakes {
			req.TimerWakes = 1
		}
		if source.managedPlain != nil && req.TimerWakes != 1 {
			return "", ErrProtectedUnsupported
		}
		fields, err := slot.child.exchangeProtectedLimit(req, helperRequestBytes+goalObjectiveRequestBytes+int(req.TimerWakes)*len(`,"timer_wakes":1`))
		if err != nil {
			return "", err
		}
		return decodePublicGoalObjective(fields, scope.Owner.SessionID, req)
	})
}

func decodePublicGoalObjective(fields helperFields, session string, req goalObjectiveRequest) (string, error) {
	var kind, owner, objective string
	if fields.read("type", &kind) && (kind == "coverage_hold" || kind == "error") {
		return "", protectedRefusal(fields, kind)
	}
	// The echo contains only ASCII identifiers, field names and decimal
	// counters, and the native helper echoes the parsed request in field order.
	echo, err := json.Marshal(req)
	bound, ok := readHelperWatermark(fields["page_watermark"])
	if kind != "protected_goal_objective" || len(fields) != 5 ||
		!fields.read("session", &owner) || owner != session || err != nil ||
		!bytes.Equal(fields["request"], echo) || !ok || helperWatermark(bound) != req.Watermark ||
		!fields.read("objective", &objective) || len(objective) == 0 || len(objective) > helperTextBytes ||
		strings.ContainsRune(objective, 0) {
		return "", ErrSourceLost
	}
	return objective, nil
}
