package history

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	source, base, cursor, step, err := p.openPublicGoalRead(ctx, admission, frozen, scope, recheck)
	if err != nil {
		return nil, err
	}
	req := goalObjectiveRequest{publicDisplayRequest: base, Selection: goalObjectiveSelector(scope, row), GoalField: selector}
	limit := helperRequestBytes + goalObjectiveRequestBytes
	if selector != "" {
		limit += len(`,"goal_field":""`) + len(selector)
	}
	return runPublicGoalStep(ctx, source, step, cursor, admission.TimerWakes, limit, &req.publicDisplayRequest, &req,
		func(fields helperFields) (*string, error) {
			return decodePublicGoalField(fields, scope.Owner.SessionID, req)
		})
}

func goalObjectiveSelector(scope sessionview.GoalReadScope, row sessionview.GoalRow) goalObjectiveSelection {
	return goalObjectiveSelection{ID: row.ID, GoalSetRevision: scope.GoalSetRevision, Revision: row.Revision,
		Status: row.Status, Parent: row.Parent, ReplacedBy: row.ReplacedBy}
}

func (p *HelperPool) openPublicGoalRead(ctx context.Context, admission PublicDisplayAdmission, frozen sessionview.State,
	scope sessionview.GoalReadScope, recheck func(context.Context) error,
) (publicDisplaySource, publicDisplayRequest, readStepCursor, *ReadStep, error) {
	step := activeReadStep(ctx)
	var cursor readStepCursor
	if recheck == nil || frozen.Active != (admission.ActivePin != nil) ||
		frozen.ActiveGoals.Owner != scope.Owner || frozen.ActiveGoals.GoalSetRevision != scope.GoalSetRevision ||
		frozen.GoalPolicy != scope.Policy || !scope.Policy.Present() {
		return publicDisplaySource{}, publicDisplayRequest{}, cursor, nil, ErrSourceLost
	}
	source, err := p.openPublicDisplaySource(admission, nil)
	if err != nil {
		return publicDisplaySource{}, publicDisplayRequest{}, cursor, nil, err
	}
	helper := source.helper
	helper.member.objective = true
	helper.checkPagingPin = recheck
	snapshot, bound := helper.key.protected.source, helper.pagingBound
	if snapshot.Owner.SessionID != scope.Owner.SessionID || snapshot.Owner.InstanceID != scope.Owner.InstanceID ||
		bound != (Watermark{Sequence: frozen.Sequence, End: frozen.End, SHA256: frozen.SHA256}) {
		return publicDisplaySource{}, publicDisplayRequest{}, cursor, nil, ErrSourceLost
	}
	cursor.cut = bound
	proof, err := json.Marshal([]any{scope, frozen.AuthDirectory, frozen.Provider,
		frozen.Model, frozen.Effort, frozen.ServiceTier, frozen.Schema})
	if err != nil {
		return publicDisplaySource{}, publicDisplayRequest{}, cursor, nil, ErrSourceLost
	}
	helper.goalRead = goalReadIdentity{proof: sha256.Sum256(proof), turn: frozen.ActiveTurnID, active: frozen.Active}
	cursor.goal = helper.goalRead
	if step != nil {
		if !helper.readSteps || step.Lane() != 0 && step.Lane() != ReadStepGoal {
			return publicDisplaySource{}, publicDisplayRequest{}, cursor, nil, ErrReadStepDenied
		}
		if step.slot != nil {
			old := step.cursor
			if cursor.goal != old.goal ||
				!(cursor.cut == old.cut || cursor.goal.active && sameOrLaterBound(cursor.cut, old.cut)) {
				return publicDisplaySource{}, publicDisplayRequest{}, readStepCursor{}, nil, ErrReadStepDenied
			}
			cursor.cut = old.cut
		}
	}
	return source, publicDisplayRequest{Watermark: helperWatermark(cursor.cut),
		Directory: protectedIdentity(snapshot.Directory), Journal: protectedIdentity(snapshot.Journal),
		Through: cursor.cut.Sequence, InputSHA: source.inputSHA256}, cursor, step, nil
}

func runPublicGoalStep[T any](ctx context.Context, source publicDisplaySource, step *ReadStep, cursor readStepCursor,
	timerWakes bool, limit int, base *publicDisplayRequest, request any, decode func(helperFields) (T, error),
) (T, error) {
	var wakes uint8
	if timerWakes {
		wakes = 1
	}
	return runPublicReadStep(ctx, source, false, step, cursor, wakes, limit, base, request,
		func(raw json.RawMessage) bool { return echoesPublicGoalRequest(raw, request) }, decode)
}

func echoesPublicGoalRequest(raw json.RawMessage, request any) bool {
	echo, err := json.Marshal(request)
	return err == nil && bytes.Equal(raw, echo)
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
	bound, ok := readHelperWatermark(fields["page_watermark"])
	if kind != replyType || len(fields) != 5 ||
		!fields.read("session", &owner) || owner != session ||
		!echoesPublicGoalRequest(fields["request"], req) || !ok || helperWatermark(bound) != req.Watermark {
		return nil, ErrSourceLost
	}
	return decodePublicGoalValue(fields[fieldKey], req.GoalField)
}

func decodePublicGoalValue(raw json.RawMessage, field sessionview.GoalField) (*string, error) {
	if field == sessionview.GoalWaitFor && bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var value string
	if json.Unmarshal(raw, &value) != nil || len(value) == 0 || len(value) > helperTextBytes || strings.ContainsRune(value, 0) {
		return nil, ErrSourceLost
	}
	return &value, nil
}

// PublicGoalFieldSelection must come from the current admitted directory.
// It is used only for the ordered fields unavailable through SV/1.
type PublicGoalFieldSelection struct {
	Row   sessionview.GoalRow
	Field sessionview.GoalField
}

type publicGoalFieldSelection struct {
	Selection goalObjectiveSelection `json:"goal_objective"`
	Field     sessionview.GoalField  `json:"goal_field"`
}

type publicGoalFieldsRequest struct {
	publicDisplayRequest
	Fields []publicGoalFieldSelection `json:"goal_fields"`
}

const maxPublicGoalFields = 6

// ReadPublicGoalFields reduces one exact journal for the current ordered
// fallback subset. A partial response never supplies any value.
func (p *HelperPool) ReadPublicGoalFields(ctx context.Context, admission PublicDisplayAdmission, frozen sessionview.State,
	scope sessionview.GoalReadScope, selections []PublicGoalFieldSelection, recheck func(context.Context) error,
) ([]*string, error) {
	if !admission.ReadSteps || activeReadStep(ctx) == nil || len(selections) == 0 || len(selections) > maxPublicGoalFields {
		return nil, ErrReadStepDenied
	}
	req := publicGoalFieldsRequest{Fields: make([]publicGoalFieldSelection, 0, len(selections))}
	type fieldKey struct {
		id    string
		field sessionview.GoalField
	}
	seen := make(map[fieldKey]bool, len(selections))
	for _, selection := range selections {
		key := fieldKey{selection.Row.ID, selection.Field}
		if seen[key] || selection.Row.Status != sessionview.GoalBlocked ||
			selection.Field != sessionview.GoalObjective && selection.Field != sessionview.GoalBlocker && selection.Field != sessionview.GoalWaitFor {
			return nil, ErrSourceLost
		}
		seen[key] = true
		req.Fields = append(req.Fields, publicGoalFieldSelection{goalObjectiveSelector(scope, selection.Row), selection.Field})
	}
	source, base, cursor, step, err := p.openPublicGoalRead(ctx, admission, frozen, scope, recheck)
	if err != nil {
		return nil, err
	}
	req.publicDisplayRequest = base
	limit := helperRequestBytes + len(`,"goal_fields":[]`) + len(req.Fields)*(goalObjectiveRequestBytes+len(`{"goal_field":"objective"},`))
	return runPublicGoalStep(ctx, source, step, cursor, admission.TimerWakes, limit, &req.publicDisplayRequest, &req,
		func(fields helperFields) ([]*string, error) {
			return decodePublicGoalFields(fields, scope.Owner.SessionID, req)
		})
}

func decodePublicGoalFields(fields helperFields, session string, req publicGoalFieldsRequest) ([]*string, error) {
	var kind, owner string
	if fields.read("type", &kind) && (kind == "coverage_hold" || kind == "error") {
		return nil, protectedRefusal(fields, kind)
	}
	bound, ok := readHelperWatermark(fields["page_watermark"])
	var values []json.RawMessage
	if kind != "protected_goal_fields" || len(fields) != 5 ||
		!fields.read("session", &owner) || owner != session ||
		!echoesPublicGoalRequest(fields["request"], req) || !ok || helperWatermark(bound) != req.Watermark ||
		!fields.read("values", &values) || len(values) != len(req.Fields) {
		return nil, ErrSourceLost
	}
	decoded := make([]*string, len(values))
	for i, value := range values {
		text, err := decodePublicGoalValue(value, req.Fields[i].Field)
		if err != nil {
			return nil, err
		}
		decoded[i] = text
	}
	return decoded, nil
}
