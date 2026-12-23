package hostcontroller

import (
	"context"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

var recoveryHelperPathPattern = regexp.MustCompile(`^/nix/store/[a-z0-9]{32}-[^/]+/bin/workspace-snajpagent-update-host$`)

// WithRecoveryHelper selects the qualified additive StartUpdate helper for
// an explicit same-boot recovery. All incumbent host commands use the original
// helper and invocation ledger.
func (c *Controller) WithRecoveryHelper(path string) (*Controller, error) {
	if c == nil || !cleanAbsolute(path) || !recoveryHelperPathPattern.MatchString(path) || path == c.updateHelper {
		return nil, ErrIdentity
	}
	bound := *c
	bound.recoveryHelper = path
	return &bound, nil
}

// WithAssistedRecoveryHelper binds only the additive helper on this controller.
func (c *Controller) WithAssistedRecoveryHelper(path string, assistance *RecoveryAssistance) (*Controller, error) {
	if assistance == nil {
		return nil, ErrIdentity
	}
	bound, err := c.WithRecoveryHelper(path)
	if err != nil {
		return nil, err
	}
	bound.recoveryRun = assistance.run
	return bound, nil
}

func (c *Controller) runRecoveryHelper(ctx context.Context, args []string) ([]byte, int, error) {
	if c.recoveryRun != nil {
		return c.recoveryRun(ctx, c.recoveryHelper, args)
	}
	return c.run(ctx, c.recoveryHelper, args)
}

// CheckRecoveryHelper passively checks the additive helper's installed pair.
// The caller must independently verify that pair against the authorized source
// and target and complete its pre-Stop admission.
func (c *Controller) CheckRecoveryHelper(ctx context.Context) error {
	if c == nil || c.recoveryHelper == "" {
		return ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, HelperTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	output, code, err := c.runRecoveryHelper(ctx, []string{"start-update"})
	var schema int
	var outcome string
	if ctx.Err() != nil || err != nil || code != 0 || len(output) > replyLimit || !utf8.Valid(output) ||
		decodeExactFields(output, map[string]any{"schema": &schema, "outcome": &outcome}) != nil ||
		schema != 2 || outcome != "update_ready" {
		return ErrUnavailable
	}
	return nil
}

// StartRecovery requests the exact staged replacement on the same boot. Its
// caller has proved durable retirement and retained the stopped operation's
// admission through issue. A lost reply is reconciled only via Inspect of ref.
func (c *Controller) StartRecovery(ctx context.Context, d supervisor.Descriptor, ref RequestRef, old InvocationRef) (HostObservation, error) {
	var zero HostObservation
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if !old.valid() || old.InstanceID != ref.InstanceID || old.RequestID != d.ReplacesRequestID {
		return zero, ErrIdentity
	}
	if c.recoveryHelper == "" || c.admitStart == nil {
		return zero, ErrUnavailable
	}
	if err := c.ValidateRequest(d, ref); err != nil {
		return zero, err
	}
	stopped := func(ctx context.Context) error {
		boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		if err != nil || strings.TrimSpace(string(boot)) != old.BootID {
			return ErrIdentity
		}
		prior, err := c.InspectCurrent(ctx, old)
		if err != nil {
			return err
		}
		if prior.Outcome != Stopped {
			return ErrUnavailable
		}
		return c.checkStartAdmission(ctx)
	}
	attempt := *c
	attempt.admitStart = func(ctx context.Context) error {
		if err := stopped(ctx); err != nil {
			return err
		}
		if err := c.prepareStoppedStart(ctx, old.InstanceID, stopped); err != nil {
			return err
		}
		return stopped(ctx)
	}
	args := append(hostArgs("start-update", ref, &old),
		"--predecessor-request", old.RequestID, "--predecessor-digest", old.Digest)
	output, code, err := attempt.exchangeUsing(ctx, args, nil, attempt.runRecoveryHelper)
	if err != nil {
		return zero, err
	}
	reply, err := decodeHostReply(output, code, ref)
	if err != nil {
		return zero, err
	}
	if reply.BootID != "" && reply.BootID != old.BootID || reply.InvocationID == old.InvocationID {
		return zero, ErrUnavailable
	}
	return reply, nil
}
