package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

func projectSnajpagentProvider(catalog codexproviders.Catalog, gatewayID string, request snajpagentNewRequest) (providerconfig.Config, error) {
	var config providerconfig.Config
	gateway, err := catalog.Find(gatewayID)
	if err != nil || gateway.Kind != "codex-lb" {
		return config, sessionlaunch.ErrHeld
	}
	selected, err := catalog.Find(request.HostProvider)
	if err != nil {
		return config, sessionlaunch.ErrHeld
	}
	var native providerconfig.ProfileID
	switch {
	case selected.ID == "openai" && selected.Kind == "subscription":
		native = providerconfig.Subscription
	case selected.ID == gateway.ID && selected.Kind == "codex-lb":
		native = providerconfig.Gateway
	default:
		return config, sessionlaunch.ErrHeld
	}
	if native != request.Profile {
		return config, sessionlaunch.ErrConflict
	}
	return providerconfig.Config{
		GatewayBaseURL: gateway.BaseURL,
		GatewayKeyFile: gateway.TokenFile,
		Primary: providerconfig.Selection{
			Profile: native,
			Model:   providerconfig.Model{ID: request.Model, Effort: request.Effort},
		},
	}, nil
}

func (services *SnajpagentNewServices) deliveryStoreVersion() int {
	return inputdelivery.ManagedStoreVersion(services != nil && services.ManagedSessionV1)
}

// Bind the prospective paired writer to the trusted workspace and selected
// gateway. The handoff and worker recheck the declaration, read authority
// and exact accepted receipt under their own exclusions.
func (s *Server) bindInstalledPairedNew(runtime *snajpagentNewRuntime, installed *SnajpagentNewServices) {
	scope := inputdelivery.ManagedProvisionScope{
		WorkspaceName: s.config.WorkspaceName,
		Workspace:     s.config.Workspace,
		StoreVersion:  installed.deliveryStoreVersion(),
	}
	root, gateway := s.config.UserStateRoot, installed.GatewayProvider
	runtime.managedPolicy = func(ctx context.Context, receipt snajpagentCreationReceipt) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		request, input := receipt.Request, receipt.Request.InitialInput
		text := strings.TrimSpace(input.Text)
		if s.config.SnajpagentNew != installed || installed.GatewayTurns != GatewayTurnsWrite || installed.GatewayTextV1 ||
			installed.GatewayProvider != gateway || !receipt.matchesInstalledProvider(gateway) || gateway == "openai" ||
			input.BrowserID != request.PreparationID || strings.HasPrefix(text, "/") ||
			(len(input.AttachmentIDs) == 0 && (text == "" || input.WireSHA256 != planDigest(text))) {
			return sessionlaunch.ErrHeld
		}
		if len(input.AttachmentIDs) != 0 {
			if err := s.checkSnajpagentNewUpload(ctx); err != nil {
				return err
			}
		}
		if request.AutomaticGoal && (!receipt.Snajpagent.GoalPolicyV1 || installed.CheckGoalPolicy == nil ||
			installed.CheckGoalPolicy(ctx) != nil) {
			return sessionlaunch.ErrHeld
		}
		if request.Team != nil && receipt.Snajpagent.GoalPolicyV1 && installed.checkNativeTeamGoals(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return receipt.validate(scope.WorkspaceName, scope.Workspace, request.Slug)
	}
	runtime.openProvisionedDelivery = func(ctx context.Context, gate inputdelivery.Gate) (snajpagentDeliveryStore, error) {
		if err := ctx.Err(); err != nil {
			return snajpagentDeliveryStore{}, err
		}
		store, err := inputdelivery.OpenProvisionedManaged(ctx, root, scope, gate)
		return snajpagentDeliveryStore{managed: store, scope: scope}, err
	}
}

// Keep the receipt and destination admission on the retained controller.
// Only callers that proved an unissued attempt may bind action admission.
func (s *Server) snajpagentActionController(retained *sessionlaunch.Controller, receipt snajpagentCreationReceipt, policy func(context.Context, snajpagentCreationReceipt) error, pin *SnajpagentEnrollmentPin) sessionlaunch.Controller {
	action := *retained
	action.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
		return s.requireSnajpagentNewActionWithPin(ctx, receipt, policy, func(ctx context.Context) error { return retained.Admit(ctx, ref, id) }, pin)
	}
	return action
}

func (s *Server) requireSnajpagentNewAction(ctx context.Context, receipt snajpagentCreationReceipt, policy func(context.Context, snajpagentCreationReceipt) error, admit func(context.Context) error) (result error) {
	if !receipt.Snajpagent.authBound() {
		return s.requireSnajpagentNewActionWithPin(ctx, receipt, policy, admit, nil)
	}
	if err := s.checkSnajpagentNewActionPolicy(ctx, receipt, policy, admit); err != nil {
		return err
	}
	pin, err := s.openInstalledSnajpagentNewEnrollment(ctx, receipt)
	if err != nil || pin == nil {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	defer func() { result = errors.Join(result, pin.Close()) }()
	if err := pin.sampleValid(ctx); err != nil {
		return err
	}
	return s.requireSnajpagentNewActionWithPin(ctx, receipt, policy, admit, pin)
}

func (s *Server) requireSnajpagentNewActionWithPin(ctx context.Context, receipt snajpagentCreationReceipt, policy func(context.Context, snajpagentCreationReceipt) error, admit func(context.Context) error, pin *SnajpagentEnrollmentPin) error {
	check := func(ctx context.Context) error { return s.checkSnajpagentNewActionPolicy(ctx, receipt, policy, admit) }
	if err := check(ctx); err != nil {
		return err
	}
	if s.config.SnajpagentNew == nil {
		return nil
	}
	config, err := s.installedSnajpagentSelection(receipt.Request)
	if err != nil {
		return err
	}
	if err := s.admitInstalledSnajpagentConfigWithPin(ctx, config, receipt, pin); err != nil {
		return err
	}
	// The offline sample and admission can wait. Reopen both authorities
	// and match the original pin again before handing back control.
	if err := check(ctx); err != nil {
		return err
	}
	if pin != nil {
		return pin.check(ctx)
	}
	return nil
}

func (s *Server) checkSnajpagentNewActionPolicy(ctx context.Context, receipt snajpagentCreationReceipt, policy func(context.Context, snajpagentCreationReceipt) error, admit func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if installed := s.config.SnajpagentNew; installed != nil && installed.GatewayTurns != "" {
		request := receipt.Request
		if installed.GatewayTurns != GatewayTurnsWrite || installed.GatewayTextV1 || policy == nil ||
			!receipt.matchesInstalledProvider(installed.GatewayProvider) ||
			len(request.InitialInput.AttachmentIDs) != 0 && s.checkSnajpagentNewUpload(ctx) != nil ||
			(receipt.Snajpagent.IRCControlVersion != 0 && !s.snajpagentTeamPackageAvailable()) {
			return sessionlaunch.ErrHeld
		}
		if !receipt.Snajpagent.NativeDirect && request.Team == nil && request.Fork == nil &&
			(installed.SelectionMenu != nil || receipt.Snajpagent.OriginalEffortFallback) && installed.checkSelectionMenu(ctx, receipt.Snajpagent) != nil {
			return sessionlaunch.ErrHeld
		}
		if receipt.Snajpagent.NativeDirect && installed.checkSelectionMenu(ctx, receipt.Snajpagent) != nil {
			return sessionlaunch.ErrHeld
		}
		if receipt.Snajpagent.IRCControlVersion != 0 {
			if err := installed.CheckTeam(ctx); err != nil {
				return err
			}
		}
	}
	if receipt.Request.Team != nil {
		if !s.snajpagentNewTeamRouteAvailable(ctx, receipt.Snajpagent) {
			return sessionlaunch.ErrHeld
		}
	}
	if err := admit(ctx); err != nil {
		return err
	}
	if err := s.requireProviderAdmission(); err != nil {
		return err
	}
	if policy != nil {
		if err := policy(ctx, receipt); err != nil {
			return errors.Join(sessionlaunch.ErrHeld, err)
		}
		// The policy itself can wait. Keep the retained fence current.
		if err := admit(ctx); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *Server) installedSnajpagentProvider(ctx context.Context, receipt snajpagentCreationReceipt) (providerconfig.Config, error) {
	config, err := s.installedSnajpagentSelection(receipt.Request)
	if err != nil {
		return config, err
	}
	if err := s.admitInstalledSnajpagentConfig(ctx, config, receipt); err != nil {
		return providerconfig.Config{}, err
	}
	return config, nil
}

// Verify the retained lead config against the current root menu before staging
// any of its Full peers. The caller separately admits the pinned enrollment.
func (s *Server) installedSnajpagentProviderConfig(receipt snajpagentCreationReceipt) ([]byte, error) {
	config, err := s.installedSnajpagentSelection(receipt.Request)
	if err != nil {
		return nil, err
	}
	return snajpagentAcceptedProvider(config, receipt, s.config.SnajpagentNew.providerMenu(receipt.Snajpagent))
}

func (s *Server) installedSnajpagentSelection(request snajpagentNewRequest) (providerconfig.Config, error) {
	installed := s.config.SnajpagentNew
	if installed == nil {
		return providerconfig.Config{}, sessionlaunch.ErrHeld
	}
	web := s.config.snajpagentWebNew
	countOff := web != nil && web.runtime.installedWeb
	if mode := installed.GatewayTurns; mode != "" {
		if (mode != GatewayTurnsRead && mode != GatewayTurnsWrite) || installed.GatewayTextV1 {
			return providerconfig.Config{}, sessionlaunch.ErrHeld
		}
		countOff = true
	} else if countOff && !installed.GatewayTextV1 {
		return providerconfig.Config{}, sessionlaunch.ErrHeld
	}
	if countOff && ((request.HostProvider != installed.GatewayProvider || request.Profile != providerconfig.Gateway) &&
		(installed.GatewayTurns == "" || installed.DirectSelectionMenu == nil ||
			request.HostProvider != "openai" || request.Profile != providerconfig.Subscription) ||
		request.AutomaticGoal && !s.snajpagentGoalLaunchQualified()) {
		return providerconfig.Config{}, sessionlaunch.ErrHeld
	}
	catalog, err := installed.snajpagentProviderCatalog()
	if err != nil {
		return providerconfig.Config{}, fmt.Errorf("%w: installed provider catalog unavailable", sessionlaunch.ErrHeld)
	}
	config, err := projectSnajpagentProvider(catalog, installed.GatewayProvider, request)
	config.GatewayExactTokenCountOff = countOff
	return config, err
}

func (services *SnajpagentNewServices) snajpagentProviderCatalog() (codexproviders.Catalog, error) {
	if services.readProviderCatalog != nil {
		return services.readProviderCatalog()
	}
	return codexproviders.ReadCatalog(codexproviders.DefaultCatalog)
}

// The gateway uses an installed file reference. Keep credential contents
// inside native execution. A private auth directory is a launch prerequisite
// even for the gateway. Subscription needs separate positive native evidence.
func checkInstalledSnajpagentEnrollment(ctx context.Context, config providerconfig.Config, installed *SnajpagentNewServices) error {
	return checkInstalledSnajpagentEnrollmentWithPin(ctx, config, installed, nil)
}

func checkInstalledSnajpagentEnrollmentWithPin(ctx context.Context, config providerconfig.Config, installed *SnajpagentNewServices, pin *SnajpagentEnrollmentPin) error {
	if ctx.Err() != nil || config.Fallback != nil {
		return sessionlaunch.ErrHeld
	}
	if config.Primary.Profile == providerconfig.Subscription {
		if pin != nil {
			return pin.check(ctx)
		}
		if installed.CheckSubscriptionEnrollment == nil {
			return fmt.Errorf("%w: native subscription enrollment observation unavailable", sessionlaunch.ErrHeld)
		}
		state, err := installed.CheckSubscriptionEnrollment(ctx)
		if err == nil && ctx.Err() == nil && state == EnrollmentValid {
			return nil
		}
		return fmt.Errorf("%w: local subscription enrollment is unproved", sessionlaunch.ErrHeld)
	}
	if config.Primary.Profile != providerconfig.Gateway {
		return sessionlaunch.ErrHeld
	}
	authDirectory := installed.AuthDirectory
	if real, err := filepath.EvalSymlinks(authDirectory); err != nil || real != authDirectory {
		return fmt.Errorf("%w: workspace auth directory unavailable", sessionlaunch.ErrHeld)
	}
	if err := privatePreparationDirectory(authDirectory); err != nil {
		return fmt.Errorf("%w: workspace auth directory unavailable", sessionlaunch.ErrHeld)
	}
	if !snajpagentGatewayKeyReadable(config.GatewayKeyFile) {
		return fmt.Errorf("%w: installed gateway credential file unavailable", sessionlaunch.ErrHeld)
	}
	return nil
}

func snajpagentGatewayKeyReadable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0 &&
		unix.Faccessat(unix.AT_FDCWD, path, unix.R_OK, unix.AT_EACCESS) == nil
}

func (s *Server) admitInstalledSnajpagentConfig(ctx context.Context, config providerconfig.Config, receipt snajpagentCreationReceipt) error {
	return s.admitInstalledSnajpagentConfigWithPin(ctx, config, receipt, nil)
}

func (s *Server) admitInstalledSnajpagentConfigWithPin(ctx context.Context, config providerconfig.Config, receipt snajpagentCreationReceipt, pin *SnajpagentEnrollmentPin) error {
	menu := s.config.SnajpagentNew.providerMenu(receipt.Snajpagent)
	if receipt.Snajpagent.authBound() && pin == nil ||
		receipt.Snajpagent.NativeDirect && !snajpagentGatewayKeyReadable(config.GatewayKeyFile) {
		return sessionlaunch.ErrHeld
	}
	if _, err := snajpagentAcceptedProvider(config, receipt, menu); err != nil {
		return err
	}
	if err := checkInstalledSnajpagentEnrollmentWithPin(ctx, config, s.config.SnajpagentNew, pin); err != nil {
		return err
	}
	if s.installedSnajpagentNeedsEnrollment(receipt) && menu != nil && len(menu.Profiles) == 2 {
		if pin != nil {
			return pin.check(ctx)
		}
		check := s.config.SnajpagentNew.CheckSubscriptionEnrollment
		if check == nil {
			return sessionlaunch.ErrHeld
		}
		state, err := check(ctx)
		if err != nil || state != EnrollmentValid || ctx.Err() != nil {
			return sessionlaunch.ErrHeld
		}
	}
	return nil
}

func (s *Server) authorizeInstalledSnajpagentProvider(ctx context.Context, receipt snajpagentCreationReceipt, check func(context.Context) error) (providerconfig.Config, error) {
	return s.authorizeInstalledSnajpagentProviderWithPin(ctx, receipt, check, nil)
}

func (s *Server) authorizeInstalledSnajpagentProviderWithPin(ctx context.Context, receipt snajpagentCreationReceipt, check func(context.Context) error, pin *SnajpagentEnrollmentPin) (providerconfig.Config, error) {
	request := receipt.Request
	config, err := s.installedSnajpagentSelection(request)
	if err != nil {
		return config, err
	}
	ctx, cancel := context.WithTimeout(ctx, snajpagentReceiptProviderTimeout(receipt))
	defer cancel()
	if pin == nil && s.installedSnajpagentNeedsEnrollment(receipt) && s.config.SnajpagentNew.OpenSubscriptionEnrollment != nil {
		if _, err := snajpagentAcceptedProvider(config, receipt, s.config.SnajpagentNew.providerMenu(receipt.Snajpagent)); err != nil {
			return providerconfig.Config{}, err
		}
		if err := check(ctx); err != nil {
			return providerconfig.Config{}, err
		}
		pin, err = s.openInstalledSnajpagentNewEnrollment(ctx, receipt)
		if err != nil {
			return providerconfig.Config{}, err
		}
		defer pin.Close()
		if err := pin.sampleValid(ctx); err != nil {
			return providerconfig.Config{}, err
		}
	}
	if err := s.admitInstalledSnajpagentConfigWithPin(ctx, config, receipt, pin); err != nil {
		return providerconfig.Config{}, err
	}
	if err := check(ctx); err != nil {
		return providerconfig.Config{}, err
	}
	if !receipt.Snajpagent.NativeDirect {
		if err := s.readSnajpagentNewModelMembership(ctx, request); err != nil {
			return providerconfig.Config{}, err
		}
	}
	// Match a fresh catalog projection after the model query. This holds a
	// withdrawn or changed source even if the old catalog returned a model.
	if err := check(ctx); err != nil {
		return providerconfig.Config{}, err
	}
	current, err := s.installedSnajpagentSelection(request)
	if err != nil {
		return providerconfig.Config{}, err
	}
	if current != config {
		return providerconfig.Config{}, sessionlaunch.ErrConflict
	}
	if pin != nil {
		if err := pin.sampleValid(ctx); err != nil {
			return providerconfig.Config{}, err
		}
	}
	if err := s.admitInstalledSnajpagentConfigWithPin(ctx, current, receipt, pin); err != nil {
		return providerconfig.Config{}, err
	}
	if err := check(ctx); err != nil {
		return providerconfig.Config{}, err
	}
	if pin != nil {
		if err := pin.check(ctx); err != nil {
			return providerconfig.Config{}, err
		}
	}
	return current, nil
}

func snajpagentReceiptProviderTimeout(receipt snajpagentCreationReceipt) time.Duration {
	if receipt.Schema == snajpagentWholeForkReceiptSchema && receipt.Request.WholeFork != nil && receipt.Request.Team != nil {
		return 60 * time.Second
	}
	return 20 * time.Second
}

// Opening a pin does not authorize an effect. The caller retains the existing
// admission and owns the pin through the exact locked attempt.
func (s *Server) openInstalledSnajpagentNewEnrollment(ctx context.Context, receipt snajpagentCreationReceipt) (*SnajpagentEnrollmentPin, error) {
	if !s.installedSnajpagentNeedsEnrollment(receipt) || s.config.SnajpagentNew.OpenSubscriptionEnrollment == nil {
		return nil, nil
	}
	pin, err := s.config.SnajpagentNew.OpenSubscriptionEnrollment(ctx)
	if err != nil || pin == nil || pin.Directory.Inode == 0 || pin.Close == nil || pin.Sample == nil || pin.Recheck == nil {
		if pin != nil && pin.Close != nil {
			pin.Close()
		}
		return nil, sessionlaunch.ErrHeld
	}
	return pin, nil
}

type managedNewEnrollmentRefusal string

func (refusal managedNewEnrollmentRefusal) Error() string { return string(refusal) }

const (
	managedNewEnrollmentSignIn   managedNewEnrollmentRefusal = "Sign in to Codex for Snajpagent, or choose the gateway."
	managedNewEnrollmentRenew    managedNewEnrollmentRefusal = "Renew the Snajpagent Codex login, or choose the gateway."
	managedNewGatewaySignIn      managedNewEnrollmentRefusal = "Sign in to Codex for Snajpagent to start this session."
	managedNewGatewaySignInAgain managedNewEnrollmentRefusal = "Sign in to Codex again for Snajpagent to start this session."
)

// Only the fresh New path calls this before any reservation or attachment
// claim. Re-open editing only for a closed observation of the original
// enrollment directory and an exact UUID with no accepted or uncertain write.
func (s *Server) sampleFreshManagedNewEnrollment(ctx context.Context, receipt snajpagentCreationReceipt, app string,
	policy func(context.Context, snajpagentCreationReceipt) error, admit func(context.Context) error, pin *SnajpagentEnrollmentPin,
) error {
	state, err := pin.Sample(ctx)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	var refusal managedNewEnrollmentRefusal
	switch state {
	case EnrollmentValid:
		return pin.check(ctx)
	case EnrollmentAbsent:
		refusal = managedNewEnrollmentSignIn
		if !receipt.Snajpagent.NativeDirect {
			refusal = managedNewGatewaySignIn
		}
	case EnrollmentExpired, EnrollmentRefreshDue:
		refusal = managedNewEnrollmentRenew
		if !receipt.Snajpagent.NativeDirect {
			refusal = managedNewGatewaySignInAgain
		}
	default:
		return sessionlaunch.ErrHeld
	}

	if s.checkSnajpagentNewActionPolicy(ctx, receipt, policy, admit) != nil ||
		receipt.Request.Team != nil && !s.snajpagentFreshNewTeamAvailable(ctx, receipt.Snajpagent, app) ||
		pin.check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	request := receipt.Request
	// Another portal process might have published this UUID at a different
	// destination during sampling. Check using the publishers' exclusion.
	err = s.withExistingCreationMetadataContext(ctx, func() error {
		_, path, err := s.readPreparationUUID(request.PreparationID)
		if err != nil || path != "" {
			return sessionlaunch.ErrHeld
		}
		slot, err := s.readCreationSlot(request.Slug)
		if err != nil || slot.present() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	})
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	return refusal
}

func (pin *SnajpagentEnrollmentPin) sampleValid(ctx context.Context) error {
	if state, err := pin.Sample(ctx); err != nil || state != EnrollmentValid {
		return sessionlaunch.ErrHeld
	}
	return pin.check(ctx)
}

func (pin *SnajpagentEnrollmentPin) check(ctx context.Context) error {
	if pin.Recheck(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

func (pin *SnajpagentEnrollmentPin) matches(state sessionview.State) bool {
	return state.AuthDirectory == pin.Directory
}

// The caller freezes the exact provider selection under admission and
// revalidates it after this bounded query.
func (s *Server) readSnajpagentNewModelMembership(ctx context.Context, request snajpagentNewRequest) error {
	models, err := codexproviders.ReadModels(ctx, s.config.HostProfile, s.config.Workspace, s.config.WorkspaceName, request.HostProvider)
	if err != nil {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	if err := validateModelMembership(models, codex.ThreadSettings{
		Model: request.Model, ReasoningEffort: request.Effort,
	}, false); err != nil {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	if request.Team != nil {
		for _, member := range request.Team.Preset.Members {
			if err := validateModelMembership(models, codex.ThreadSettings{
				Model: member.Model, ReasoningEffort: member.Effort,
			}, false); err != nil {
				return errors.Join(sessionlaunch.ErrHeld, err)
			}
		}
	}
	return ctx.Err()
}
