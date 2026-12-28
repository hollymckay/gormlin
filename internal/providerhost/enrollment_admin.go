package providerhost

import (
	"errors"
	"log/slog"
	"sync"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// EnrollmentAdmin owns the narrow provider-enrollment admission boundary. It
// retains only trusted authorities and never stores resolved credential handles.
type EnrollmentAdmin struct {
	db           *homes.Homes
	config       *config.Authority
	resources    *Resources
	log          *slog.Logger
	gate         chan struct{}
	operationsMu sync.Mutex
	operations   map[seam.OpaqueID]map[*connectionOperation]struct{}
	enrollments  commandCalls[seam.ProviderRouteEnrollmentReply]
}

func NewEnrollmentAdmin(db *homes.Homes, authority *config.Authority, resources *Resources, log *slog.Logger) *EnrollmentAdmin {
	if log == nil {
		log = slog.Default()
	}
	return &EnrollmentAdmin{db: db, config: authority, resources: resources, log: log, gate: make(chan struct{}, 1)}
}

func NewProviderRouteEnrollmentAdmin(db *homes.Homes, authority *config.Authority, resources *Resources, log *slog.Logger) seam.ProviderRouteEnrollmentAdmin {
	return NewEnrollmentAdmin(db, authority, resources, log)
}

func enrollmentFailureCategory(err error) (string, string) {
	var typed seam.TypedError
	if errors.As(err, &typed) {
		return string(typed.Code), typed.UnderlyingCause.Type
	}
	return string(seam.CodeRouteUnavailable), "activation_error"
}
