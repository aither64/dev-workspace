package recoveryfinish

import (
	"context"
	"os"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

// LoadTerminalBinding selects the exact existing terminal chain for a
// previously admitted link and receipt. The caller must pass the result
// to Verify with independent current admission and the completed arm.
func LoadTerminalBinding(ctx context.Context, custodyDir *os.File, link sessionlaunch.ManagedRecoveryResumeLink,
	receiptSHA256 string,
) (Binding, error) {
	var zero Binding
	if ctx.Err() != nil || custodyDir == nil || !link.Valid() || !digest(receiptSHA256) {
		return zero, sessionlaunch.ErrHeld
	}
	terminal, err := readFile(int(custodyDir.Fd()), "released.json", "")
	var finished release
	if err != nil || !decodeSorted(terminal, &finished) {
		return zero, sessionlaunch.ErrHeld
	}
	binding := Binding{
		Link: link, ReceiptSHA256: receiptSHA256,
		ReservationSHA256: finished.ReservationSHA256, HolderSHA256: finished.HolderSHA256,
		BorrowGeneration: finished.BorrowGeneration,
	}
	d, err := openDirectory(custodyDir, binding)
	if err != nil {
		return zero, err
	}
	defer d.close()
	chain, proof, err := d.terminalVerification(binding, terminal)
	if err != nil || proof.Binding != binding || d.recheckTerminal(chain) != nil || d.recheck() != nil {
		return zero, sessionlaunch.ErrHeld
	}
	return binding, ctx.Err()
}

type terminalChain struct {
	raw      []byte
	release  release
	verified []byte
}

func (d directory) terminalVerification(expected Binding, terminal []byte) (terminalChain, verification, error) {
	var chain terminalChain
	var proof verification
	finished := &chain.release
	if !decodeSorted(terminal, finished) || !digest(finished.ApprovalSHA256) {
		return chain, proof, sessionlaunch.ErrHeld
	}
	name := finishName(expected.BorrowGeneration)
	approved, err := readFile(d.root, name+".approved.json", finished.ApprovalSHA256)
	var accepted approval
	if err != nil || !decodeSorted(approved, &accepted) || accepted != finished.approval || accepted.Schema != 1 ||
		accepted.Disposition != "finish" || accepted.BorrowGeneration != expected.BorrowGeneration ||
		accepted.ReservationSHA256 != expected.ReservationSHA256 || accepted.HolderSHA256 != expected.HolderSHA256 ||
		accepted.StoppedSHA256 != expected.Link.StoppedSHA256 || !digest(accepted.VerificationSHA256) {
		return chain, proof, sessionlaunch.ErrHeld
	}
	verified, err := readFile(d.attempt, name+".verified.json", accepted.VerificationSHA256)
	if err != nil || !decodeExact(verified, &proof) || proof.Schema != 1 || proof.Disposition != "finish" || !proof.Verified ||
		proof.BorrowGeneration != expected.BorrowGeneration || proof.Binding != expected {
		return chain, proof, sessionlaunch.ErrHeld
	}
	chain.raw, chain.verified = terminal, verified
	return chain, proof, nil
}

func (d directory) recheckTerminal(chain terminalChain) error {
	finished := chain.release
	name := finishName(finished.BorrowGeneration)
	for _, pin := range []struct {
		fd           int
		name, digest string
	}{
		{d.root, "released.json", hash(chain.raw)},
		{d.root, name + ".approved.json", finished.ApprovalSHA256},
		{d.attempt, name + ".verified.json", finished.VerificationSHA256},
	} {
		if _, err := readFile(pin.fd, pin.name, pin.digest); err != nil {
			return err
		}
	}
	return nil
}
