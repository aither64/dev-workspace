package ownerlaunch

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"unicode/utf8"
)

type ForkGoal struct {
	ID          string  `json:"id"`
	Status      string  `json:"status"`
	Revision    uint64  `json:"revision"`
	Locked      bool    `json:"locked"`
	Parent      *string `json:"parent"`
	ReplacedBy  *string `json:"replaced_by"`
	Objective   string  `json:"objective"`
	TokenBudget *int64  `json:"token_budget"`
}

// ForkGoals keeps canonical ordered goal rows comparable inside immutable
// worker and creation receipts. The wire value is the array itself.
type ForkGoals string

func NewForkGoals(rows []ForkGoal) (ForkGoals, error) {
	if !validForkGoals(rows) {
		return "", errors.New("invalid managed Fork goals")
	}
	body, err := json.Marshal(rows)
	if err != nil || len(body) > forkPayloadBytes {
		return "", errors.New("managed Fork goals exceed payload limit")
	}
	return ForkGoals(body), nil
}

func (g ForkGoals) MarshalJSON() ([]byte, error) {
	if !g.valid() {
		return nil, errors.New("invalid managed Fork goals")
	}
	return []byte(g), nil
}

func (g *ForkGoals) UnmarshalJSON(body []byte) error {
	value := ForkGoals(body)
	if !value.valid() {
		return errors.New("invalid managed Fork goals")
	}
	*g = value
	return nil
}

func (g ForkGoals) valid() bool {
	if len(g) == 0 || len(g) > forkPayloadBytes {
		return false
	}
	var rows []ForkGoal
	if json.Unmarshal([]byte(g), &rows) != nil {
		return false
	}
	canonical, err := NewForkGoals(rows)
	return err == nil && bytes.Equal([]byte(g), []byte(canonical))
}

func validForkGoals(rows []ForkGoal) bool {
	if len(rows) == 0 {
		return false
	}
	order := make(map[string]int, len(rows))
	for i, row := range rows {
		if _, seen := order[row.ID]; seen || !nativeID(row.ID) || row.Revision == 0 || row.Revision > math.MaxInt64 ||
			!utf8.ValidString(row.Objective) || row.Objective == "" || len(row.Objective) > 1<<20 ||
			strings.ContainsRune(row.Objective, 0) || row.TokenBudget != nil && *row.TokenBudget <= 0 {
			return false
		}
		switch row.Status {
		case "active", "paused", "blocked", "completed", "cancelled", "replaced", "usage_limited", "budget_limited":
		default:
			return false
		}
		if (row.Status == "replaced") != (row.ReplacedBy != nil) {
			return false
		}
		order[row.ID] = i
	}
	for i, row := range rows {
		if row.Parent != nil {
			parent, found := order[*row.Parent]
			if !found || parent >= i || rows[parent].ReplacedBy == nil || *rows[parent].ReplacedBy != row.ID {
				return false
			}
		}
		if row.ReplacedBy != nil {
			replacement, found := order[*row.ReplacedBy]
			if !found || replacement <= i || rows[replacement].Parent == nil || *rows[replacement].Parent != row.ID {
				return false
			}
		}
	}
	return true
}
