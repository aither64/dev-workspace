//go:build linux

package history

import (
	"context"
	"slices"
	"strconv"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

const forkRoleVersion = 3

// Keep authorized text on the admitted source only. The pool key and helper
// request carry the commitment, even when the same slot serves another page.
type forkRoleProof struct {
	ref  ownerlaunch.ForkRoleRef
	rows []ownerlaunch.ForkRoleRow
}

func NewForkRolePageOrigin(ref ownerlaunch.ForkRoleRef, seed ownerlaunch.ForkRoleSeed) (ForkPageOrigin, error) {
	actual, err := seed.Ref()
	if err != nil || actual != ref {
		return ForkPageOrigin{}, ErrSourceLost
	}
	return ForkPageOrigin{
		Source: ref.Source, Watermark: Watermark(ref.Watermark),
		Operation: ref.Operation, SeedSHA256: ref.SHA256,
		role: &forkRoleProof{ref: ref, rows: slices.Clone(seed.Rows)},
	}, nil
}

// RoleRef returns the v3 commitment for an independently authorized seat.
func (origin ForkPageOrigin) RoleRef() ownerlaunch.ForkRoleRef {
	if origin.role == nil {
		return ownerlaunch.ForkRoleRef{}
	}
	return origin.role.ref
}

func (origin ForkPageOrigin) matchesRole(ref agentbackend.ConversationRef, startup sessionview.StartupAnchor) bool {
	if origin.role == nil {
		return startup == (sessionview.StartupAnchor{})
	}
	role := origin.role.ref
	return role.Child == ref.NativeID && role.Address == ref.Member &&
		role.Source == origin.Source && Watermark(role.Watermark) == origin.Watermark &&
		role.Operation == origin.Operation && role.SHA256 == origin.SeedSHA256 &&
		origin.SnapshotSHA256 == "" &&
		(role.Address == "lead" && startup == (sessionview.StartupAnchor{}) ||
			role.Address != "lead" && startup.Valid())
}

// VerifyForkRoleImport checks the whole inert seed through the independently
// admitted owner pin. The caller retains the original role, peer Startup and
// authorization proof until Ready publication.
func (p *HelperPool) VerifyForkRoleImport(ctx context.Context, admission ForkProtectedAdmission, ref ownerlaunch.ForkRoleRef, seed ownerlaunch.ForkRoleSeed) error {
	if admission.Pin == nil || admission.Continuity != nil || admission.MemberDirect != nil {
		return ErrSourceLost
	}
	origin, err := NewForkRolePageOrigin(ref, seed)
	if err != nil {
		return err
	}
	source, err := p.ProtectedForkTurnsSource(admission, origin)
	if err != nil {
		return err
	}
	defer source.Close()
	source.source.forkSeedOnly = true
	bound := source.source.pagingBound
	request := PageRequest{Target: admission.Conversation, Watermark: bound, Before: bound.Sequence + 1}
	for {
		page, err := source.ReadHistoryPage(ctx, request)
		if err != nil {
			return err
		}
		if !page.More {
			return source.recheck(ctx)
		}
		request.Before, request.SeedBefore = page.NextBefore, page.NextSeedBefore
	}
}

func (d *protectedTurnDecoder) roleSeed(proof helperFields) bool {
	req := d.request
	role := req.forkRole
	var version, sequence, first, total uint64
	if role == nil || len(proof) != 4 ||
		!proof.read("fork", &version) || version != forkRoleVersion ||
		!proof.read("seq", &sequence) || sequence != 2 ||
		!proof.read("first", &first) || !proof.read("total", &total) || total != uint64(len(role.rows)) {
		return false
	}
	if total == 0 {
		if first != 0 || req.SeedBefore != 0 {
			return false
		}
	} else {
		before := req.SeedBefore
		if before == 0 {
			before = total + 1
		}
		if first == 0 || first >= before || before > total+1 || before-first > uint64(len(d.rows)) {
			return false
		}
		for i, expected := range role.rows[first-1 : before-1] {
			row := d.rows[i]
			id := "fork/" + role.ref.Child + "/" + strconv.FormatUint(first+uint64(i), 10)
			if row.ID != id || row.Role != expected.Role || row.Text != expected.Text || row.Timestamp != "" {
				return false
			}
		}
		d.rows = d.rows[before-first:]
		if first > 1 {
			d.nextSeedBefore = first
		}
	}
	// A continuation may return more rows from this same journal event.
	if req.SeedBefore != 0 {
		d.start, d.end = 2, 2
		return true
	}
	return d.advance(2, 2, 0, 0)
}
