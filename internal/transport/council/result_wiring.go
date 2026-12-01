package council

import (
	"errors"
	"fmt"

	"github.com/aicouncil/aicouncil/internal/app/group"
)

// ErrInstallGroupResults is wrapped by every error InstallGroupResults
// returns; the wrapped message names the missing dependency.
var ErrInstallGroupResults = errors.New("council: install group results")

// InstallGroupResults wires Part B P9 into the group service: the
// result copy-up source over the landed Part A artifact store (W8).
// Call after InstallGroupPushdown.
//
// P10.3: production wiring is unconditional — council-server calls this
// at startup and fails fast on any error, so a missing dependency can
// no longer silently leave requirements ending at
// executed/execution_failed. (The group service itself still keeps the
// exact P8 behavior when results are never installed; only test
// constructions use that form.)
func InstallGroupResults(a *API, svc *group.Service) error {
	switch {
	case a == nil:
		return fmt.Errorf("%w: api is nil", ErrInstallGroupResults)
	case svc == nil:
		return fmt.Errorf("%w: group service is nil (InstallGroups returned nil)", ErrInstallGroupResults)
	case a.db == nil:
		return fmt.Errorf("%w: api has no persistent store (db is nil)", ErrInstallGroupResults)
	case a.artifactRepo == nil:
		return fmt.Errorf("%w: api has no artifact store (artifactRepo is nil)", ErrInstallGroupResults)
	}
	svc.EnableResults(artifactBridge{api: a})
	return nil
}
