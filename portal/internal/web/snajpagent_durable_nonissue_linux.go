package web

import (
	"context"
	"encoding/json"
	"reflect"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
)

func snajpagentIssuedNonissueProof(row inputdelivery.ManagedAttempt) inputdelivery.ManagedInputProof {
	return inputdelivery.ManagedInputProof{
		State: inputdelivery.ManagedProofRefused, RequestID: row.Claim.RequestID, TurnID: row.Intent.TurnID,
		Detail: json.RawMessage(inputdelivery.ManagedIntakeNonissueDetail),
	}
}

// Requeue only from the original issuer. A saved proof can settle a retained
// claim but never authorizes this transition. The service parent supplies the
// same bounded local cleanup allowance even when the pass deadline expired.
func (s *Server) requeueSnajpagentIssuedNonissue(store *inputdelivery.ManagedStore, queued inputdelivery.ManagedIntake,
	issued inputdelivery.ManagedAttempt, checkRead func(context.Context) error,
) error {
	if !issued.InputIssued || issued.Retired || issued.Claim == nil || issued.InputProof.State != "" {
		return inputdelivery.ErrInvalid
	}
	cleanup, cancel := context.WithTimeout(s.operationContext, time.Second)
	defer cancel()
	if err := checkRead(cleanup); err != nil {
		return err
	}
	won, err := store.RequeueUnwrittenIntake(cleanup, queued, issued, snajpagentIssuedNonissueProof(issued), time.Now().Add(2*time.Second).UnixMilli())
	if err == nil && !won {
		return inputdelivery.ErrConflict
	}
	return err
}

func snajpagentIssuedNonissue(row inputdelivery.ManagedAttempt) bool {
	return row.InputIssued && !row.Retired && row.Claim != nil &&
		reflect.DeepEqual(row.InputProof, snajpagentIssuedNonissueProof(row))
}

// Only the issuer can call this after its exact issue transaction won and
// before any native frame could have been attempted. Save retains the original
// exclusion and read authority and compares the full acknowledged attempt.
func saveSnajpagentIssuedNonissue(ctx context.Context, issued inputdelivery.ManagedAttempt,
	save func(context.Context, *inputdelivery.ManagedAttempt, inputdelivery.ManagedAttempt) error,
) error {
	if !issued.InputIssued || issued.Retired || issued.Claim == nil || issued.InputProof.State != "" {
		return inputdelivery.ErrInvalid
	}
	refused := issued
	refused.InputProof = snajpagentIssuedNonissueProof(issued)
	return save(ctx, &issued, refused)
}
