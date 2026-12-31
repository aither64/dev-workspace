package history

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
)

// ReadTeamTotals passes only the pinned journal and its authenticated cut to
// the paired reader. No conversation, configuration or provider access is needed.
func ReadTeamTotals(ctx context.Context, reader string, journal *os.File, cut Watermark, lead bool, prior *SessionCounts) (NativePage, bool, error) {
	if reader == "" || journal == nil || !cut.valid() || cut.End == 0 || cut.Sequence == 0 {
		return NativePage{}, false, ErrSourceLost
	}
	role := "peer"
	if lead {
		role = "lead"
	}
	cmd := exec.CommandContext(ctx, reader, "--internal-history-v1", "team-totals-v1", role)
	cmd.Env = []string{"LC_ALL=C"}
	cmd.ExtraFiles = []*os.File{journal}
	request, _ := json.Marshal(helperWatermark(cut))
	input := string(request) + "\n"
	if prior != nil && prior.checkpoint != "" {
		input += prior.checkpoint + "\n"
	}
	cmd.Stdin = strings.NewReader(input)
	data, err := cmd.Output()
	if err != nil {
		return NativePage{}, false, ErrSourceLost
	}
	return decodeTeamTotals(data, cut)
}

func decodeTeamTotals(data []byte, cut Watermark) (NativePage, bool, error) {
	if len(data) > 2048 {
		return NativePage{}, false, ErrSourceLost
	}
	fields := readProtectedObject(data, 5)
	var checkpoint string
	if fields["cut"] != nil {
		bound, ok := readHelperWatermark(fields["cut"])
		var offset uint64
		if !ok || bound != cut || !fields.read("offset", &offset) || offset == 0 || offset >= cut.End {
			return NativePage{}, false, ErrSourceLost
		}
		checkpoint = string(data)
		delete(fields, "cut")
		delete(fields, "offset")
	}
	var fork bool
	page := NativePage{Watermark: cut}
	if !fields.read("fork", &fork) {
		return NativePage{}, false, ErrSourceLost
	}
	if len(fields) != 3 && (len(fields) != 4 || !fields.read("timer_due_ms", &page.TimerDueMS) || page.TimerDueMS <= 0 || page.TimerDueMS > maxTimerDueMS) {
		return NativePage{}, false, ErrSourceLost
	}
	var ok bool
	page.Timing, ok = readTurnTiming(fields["timing"], sessionTimingVersion)
	if !ok {
		return NativePage{}, false, ErrSourceLost
	}
	page.Totals, ok = readSessionTiming(fields["totals"], sessionTimingVersion, page.Timing)
	if !ok || page.Totals == nil || page.Totals.Counts == nil {
		return NativePage{}, false, ErrSourceLost
	}
	page.Totals.Counts.checkpoint = checkpoint
	return page, fork, nil
}
