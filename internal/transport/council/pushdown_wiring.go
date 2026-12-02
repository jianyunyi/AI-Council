package council

import (
	"errors"
	"fmt"

	"github.com/aicouncil/aicouncil/internal/app/group"
	"github.com/aicouncil/aicouncil/internal/council/roles"
)

// ErrInstallGroupPushdown is wrapped by every error InstallGroupPushdown
// returns; the wrapped message names the missing dependency.
var ErrInstallGroupPushdown = errors.New("council: install group pushdown")

// InstallGroupPushdown wires Part B P8 into the group service: the
// red-team seat source (Part A resolver), the council task bridge and
// the model-workspace lookup. Call after InstallGroups, once a roles
// resolver exists (which needs the provider key service).
//
// P10.3: production wiring is unconditional — council-server calls this
// at startup and fails fast on any error, so a missing dependency can
// no longer silently leave the server running with push-down disabled.
// (The group service itself still keeps the exact P7 behavior when
// push-down is never installed; only test constructions use that form.)
func InstallGroupPushdown(a *API, svc *group.Service, resolver *roles.Resolver) error {
	switch {
	case a == nil:
		return fmt.Errorf("%w: api is nil", ErrInstallGroupPushdown)
	case svc == nil:
		return fmt.Errorf("%w: group service is nil (InstallGroups returned nil)", ErrInstallGroupPushdown)
	case resolver == nil:
		return fmt.Errorf("%w: roles resolver is nil (seat resolution needs the provider key service, PROVIDER_KEY_ENCRYPTION_KEY)", ErrInstallGroupPushdown)
	case a.db == nil:
		return fmt.Errorf("%w: api has no persistent store (db is nil)", ErrInstallGroupPushdown)
	case a.aiModels == nil:
		return fmt.Errorf("%w: api has no AI model registry (InstallAIModels was not run)", ErrInstallGroupPushdown)
	}
	svc.EnablePushdown(
		redTeamSeatAdapter{api: a, resolver: resolver},
		newTaskBridge(a),
		modelWSLookup{api: a},
	)
	return nil
}
