package web

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

type snajpagentResourceTracking struct {
	directory *os.File
	info      os.FileInfo
	identity  string
}

func openSnajpagentResourceTracking(lead *snajpagentHistoryLead) (*snajpagentResourceTracking, error) {
	scope := lead.audience.receipt
	path := filepath.Join(scope.Workspace, "work", scope.Slug)
	directory, err := os.OpenFile(path, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, sessionlaunch.ErrHeld
	}
	info, err := directory.Stat()
	if err != nil {
		directory.Close()
		return nil, sessionlaunch.ErrHeld
	}
	tracking := &snajpagentResourceTracking{directory: directory, info: info}
	tracking.identity, err = tracking.current(lead)
	if err != nil {
		directory.Close()
		return nil, err
	}
	return tracking, nil
}

func (tracking *snajpagentResourceTracking) current(lead *snajpagentHistoryLead) (string, error) {
	summary, err := readySnajpagentNavigationTracking(lead)
	if err != nil || summary.Schema != 8 || summary.Backend.SessionIncarnation != lead.binding.SessionIncarnation {
		return "", sessionlaunch.ErrHeld
	}
	scope := lead.audience.receipt
	path := tracking.directory.Name()
	identity, err := session.ObservationIdentity(scope.Workspace, scope.Slug, path, "")
	info, statErr := os.Lstat(path)
	if err != nil || statErr != nil || !os.SameFile(info, tracking.info) {
		return "", sessionlaunch.ErrHeld
	}
	return identity, nil
}

func (tracking *snajpagentResourceTracking) recheck(lead *snajpagentHistoryLead) error {
	identity, err := tracking.current(lead)
	if err != nil || identity != tracking.identity {
		return sessionlaunch.ErrHeld
	}
	return nil
}

type snajpagentResourceInventory struct {
	Count    countSnapshot
	Clusters []snajpagentClusterCard
	Held     []snajpagentReservationCard
	Requests []snajpagentReservationCard
}

type snajpagentClusterCard struct {
	Kind, Label, State, Notice string
	Ready, Known               bool
	ObservedAt                 time.Time
}

type snajpagentReservationCard struct {
	Name, State, Badge string
	CreatedAt          time.Time
	HeldAt             time.Time
}

func (s *Server) readSnajpagentResourceInventory(ctx context.Context, runtime *snajpagentHistoryRuntime,
	grant *snajpagentHistoryGrant, custody sessionlaunch.LeadCustody, tracking, section string,
) (snajpagentResourceInventory, error) {
	scope := grant.audience.receipt
	key := coordinationKey{workspace: scope.Workspace, name: scope.WorkspaceName, slug: scope.Slug, profile: s.hostProfile,
		section: section, grant: grant.scope, tracking: tracking, incarnation: custody.Binding.SessionIncarnation}
	payload, err := s.coordination.read(ctx, key, func(ctx context.Context) ([]byte, error) {
		lead, err := s.openSnajpagentResourceLead(ctx, runtime, grant)
		if err != nil {
			return nil, err
		}
		defer lead.release()
		if !reflect.DeepEqual(lead.custody, custody) {
			return nil, errSnajpagentResourceAudience
		}
		pin, err := openSnajpagentResourceTracking(lead)
		if err != nil {
			return nil, err
		}
		defer pin.directory.Close()
		if pin.identity != tracking {
			return nil, sessionlaunch.ErrHeld
		}

		var inventory snajpagentResourceInventory
		var readErr error
		if section == "clusters" {
			inventory = s.snajpagentClusterInventory(ctx, scope.Slug, key.incarnation)
		} else {
			raw, err := s.readCoordination(ctx, scope.Slug)
			if err != nil {
				readErr = sessionlaunch.ErrHeld
			} else {
				inventory, readErr = snajpagentReservationInventory(raw, scope.Slug, tracking)
			}
		}

		current, err := lead.reopen(ctx, scope)
		switch {
		case lead.authorityLost:
			return nil, errSnajpagentHistoryAuthority
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case err != nil || !reflect.DeepEqual(current, custody):
			return nil, errSnajpagentResourceAudience
		case pin.recheck(lead) != nil:
			return nil, sessionlaunch.ErrHeld
		case readErr != nil:
			return nil, readErr
		}
		// Cache display data only. Command output and scope proofs never enter it.
		return json.Marshal(inventory)
	}, grant.ctx.Err)
	var inventory snajpagentResourceInventory
	if err != nil {
		return inventory, err
	}
	err = json.Unmarshal(payload, &inventory)
	return inventory, err
}

func (s *Server) snajpagentClusterInventory(ctx context.Context, slug, incarnation string) snajpagentResourceInventory {
	runner := s.clusters
	// The ordinary runner's cache can retain connection material. The
	// protected cache stores only the projection made here.
	runner.Cache = nil
	if !runner.MayExist(slug) {
		return snajpagentResourceInventory{Count: clusterCount(nil)}
	}
	statuses, err := runner.InspectSessionContext(ctx, slug, incarnation)
	result := snajpagentResourceInventory{Count: clusterCount(statuses)}
	if err != nil {
		result.Count.Known = false
	}
	for _, status := range statuses {
		card := snajpagentClusterCard{Kind: status.Kind, Label: status.Label, State: status.State,
			Known: status.PresenceKnown, Ready: status.Ready, ObservedAt: status.ObservedAt}
		switch status.State {
		case "changing":
			card.Notice = "Cluster status will update when the operation finishes."
		case "unavailable":
			card.Notice = "Cluster status is unavailable."
		}
		result.Clusters = append(result.Clusters, card)
	}
	return result
}

// The coordinator resolves machine aliases before returning the machine key.
// Only the short display name and reservation state and times reach the cards.
type snajpagentCoordinationMachine struct {
	OwnerID, Machine, ShortName, State string
	Timestamps                         struct {
		CreatedAt, HeldAt time.Time
	}
}

type snajpagentCoordinationSnapshot struct {
	Schema int
	Counts struct{ Owners, Reservations *int }
	Owners []struct {
		ID, Slug, ObservationIdentity string
		Bootstrap                     bool
	}
	Reservations       []snajpagentCoordinationMachine
	ReservationHolders []struct {
		OwnerID, Slug, ObservationIdentity string
		Machines                           []snajpagentCoordinationMachine
	}
}

func snajpagentReservationInventory(raw []byte, slug, identity string) (snajpagentResourceInventory, error) {
	held := snajpagentResourceInventory{}
	var snapshot snajpagentCoordinationSnapshot
	if !utf8.Valid(raw) || rejectDuplicateCreationJSONKeys(raw) != nil || json.Unmarshal(raw, &snapshot) != nil ||
		snapshot.Schema != 1 || snapshot.Owners == nil || snapshot.Reservations == nil || snapshot.ReservationHolders == nil ||
		snapshot.Counts.Owners == nil || *snapshot.Counts.Owners != len(snapshot.Owners) ||
		snapshot.Counts.Reservations == nil || *snapshot.Counts.Reservations != len(snapshot.Reservations) {
		return held, sessionlaunch.ErrHeld
	}
	owners := make(map[string]bool)
	matched := false
	for _, owner := range snapshot.Owners {
		current := owner.Slug == slug && owner.ObservationIdentity == identity
		_, duplicate := owners[owner.ID]
		if duplicate || !queueClientMessageIDPattern.MatchString(owner.ID) || (current && !owner.Bootstrap) {
			return held, sessionlaunch.ErrHeld
		}
		owners[owner.ID] = current
		matched = matched || current
	}
	// The exact-slug portal snapshot excludes owners from old tracking. A
	// complete empty snapshot can also mean this session has never had an owner.
	if !matched && (len(snapshot.Owners) != 0 || len(snapshot.Reservations) != 0 || len(snapshot.ReservationHolders) != 0) {
		return held, sessionlaunch.ErrHeld
	}

	type machineKey struct{ owner, machine string }
	expected := make(map[machineKey]snajpagentCoordinationMachine)
	var requests []snajpagentReservationCard
	for _, machine := range snapshot.Reservations {
		current, found := owners[machine.OwnerID]
		if !found {
			return held, sessionlaunch.ErrHeld
		}
		if !current || machine.State == "released" {
			continue
		}
		card, ok := machine.card()
		if !ok {
			return held, sessionlaunch.ErrHeld
		}
		if machine.State == "requested" {
			requests = append(requests, card)
			continue
		}
		key := machineKey{machine.OwnerID, machine.Machine}
		if previous, found := expected[key]; found && previous != machine {
			return held, sessionlaunch.ErrHeld
		}
		expected[key] = machine
	}

	seen := make(map[machineKey]bool, len(expected))
	machines := make(map[string]snajpagentReservationCard)
	for _, holder := range snapshot.ReservationHolders {
		current := holder.Slug == slug && holder.ObservationIdentity == identity
		if current != owners[holder.OwnerID] {
			return held, sessionlaunch.ErrHeld
		}
		if !current {
			continue
		}
		if len(holder.Machines) == 0 {
			return held, sessionlaunch.ErrHeld
		}
		for _, machine := range holder.Machines {
			key := machineKey{holder.OwnerID, machine.Machine}
			if previous, ok := expected[key]; !ok || previous != machine {
				return held, sessionlaunch.ErrHeld
			}
			seen[key] = true
			card, _ := machine.card()
			if previous, found := machines[machine.Machine]; found && previous != card {
				return held, sessionlaunch.ErrHeld
			}
			machines[machine.Machine] = card
		}
	}
	if len(seen) != len(expected) {
		return held, sessionlaunch.ErrHeld
	}
	result := snajpagentResourceInventory{
		Count:    countSnapshot{Known: true, Value: len(machines), ObservedAt: time.Now().UTC().Format(time.RFC3339)},
		Requests: requests,
	}
	for _, card := range machines {
		result.Held = append(result.Held, card)
	}
	byName := func(a, b snajpagentReservationCard) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.State, b.State))
	}
	slices.SortFunc(result.Held, byName)
	slices.SortFunc(result.Requests, byName)
	return result, nil
}

func (machine snajpagentCoordinationMachine) card() (snajpagentReservationCard, bool) {
	validName := func(value string) bool {
		return value != "" && strings.TrimSpace(value) == value && !strings.ContainsFunc(value, unicode.IsControl)
	}
	card := snajpagentReservationCard{Name: machine.ShortName, CreatedAt: machine.Timestamps.CreatedAt.UTC(),
		HeldAt: machine.Timestamps.HeldAt.UTC()}
	switch machine.State {
	case "requested":
		card.State, card.Badge = "Waiting for reservation", "warning"
	case "held":
		card.State, card.Badge = "Reserved", "active"
	case "deployed_review":
		card.State, card.Badge = "Held for review", "active"
	case "closing":
		card.State, card.Badge = "Checking completion", "warning"
	case "blocked_recovery":
		card.State, card.Badge = "Held for recovery", "danger"
	default:
		return card, false
	}
	return card, validName(machine.Machine) && validName(machine.ShortName)
}
