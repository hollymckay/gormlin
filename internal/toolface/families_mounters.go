package toolface

// families_mounters.go — the closed mounter table, one entry per mountable
// family. Gormlin-native; nothing ported, and carrying families.go's header by
// reference: that file says why this package exists at all ("a face serves
// exactly the families its configuration names, and a family it does not name is
// neither listed nor callable"), and this file is where that rule is applied one
// family at a time.
//
// NAMED SPLIT of families.go at the table boundary, for the 300-line file
// limit. The citations/bootstrap wiring step took the eleventh family's entry
// past it (families.go stood at 317 lines, of which this table was ~117), and
// this is the seam that splits cleanly: families.go keeps the CONTRACT — the
// FamilyDeps fields with the reason each nil means what it means, KnownFamilies
// and MountFamilies — and this file keeps the MECHANISM, one nil check and one
// Register call per name. Nothing moved but the table, and no mounter changed.
//
// Each entry's comment answers the same question for its family: does a nil
// service withdraw the whole family, or degrade one action? palace_graph and
// palace_index degrade (their extra actions read a separate projection);
// everything else withdraws, because its actions are one service.

import (
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/tools/palacebackup"
	"github.com/jeffpierce/gormlin/internal/tools/palacebootstrap"
	"github.com/jeffpierce/gormlin/internal/tools/palacecitations"
	"github.com/jeffpierce/gormlin/internal/tools/palacecrosslink"
	"github.com/jeffpierce/gormlin/internal/tools/palacegraph"
	"github.com/jeffpierce/gormlin/internal/tools/palaceindex"
	"github.com/jeffpierce/gormlin/internal/tools/palacemaintenance"
	"github.com/jeffpierce/gormlin/internal/tools/palacememory"
	"github.com/jeffpierce/gormlin/internal/tools/palacerecall"
	"github.com/jeffpierce/gormlin/internal/tools/palacesemantic"
	"github.com/jeffpierce/gormlin/internal/tools/palacesimilarity"
)

// familyMounter mounts one family's definition+handler onto registry using
// deps, or reports ok=false when its required service is nil.
type familyMounter func(registry *tools.Registry, deps FamilyDeps) (ok bool)

// familyMounters is the closed set of families this leaf knows how to
// mount, keyed by the exact family name a face's `families` config entry
// must match. Adding a family here is exactly the one-line addition a
// future leaf's landed service calls for; nothing elsewhere in this
// package needs to change.
var familyMounters = map[string]familyMounter{
	palacememory.FamilyName: func(registry *tools.Registry, deps FamilyDeps) bool {
		if deps.Memory == nil {
			return false
		}
		// With recall and graph mutation present, the save route also checks
		// whether a new memory is another occurrence of an existing one
		// (occurrence_on_save.go). Without both, the family mounts its plain
		// service exactly as before.
		service := deps.Memory
		if deps.Recall != nil && deps.GraphMutation != nil {
			service = newOccurrenceOnSave(deps.Memory, deps.Recall, deps.GraphMutation, deps.GraphQuery)
		}
		palacememory.Register(registry, service)
		return true
	},
	palacegraph.FamilyName: func(registry *tools.Registry, deps FamilyDeps) bool {
		// query, link and unlink alone decide whether the family mounts. The family
		// also has `context` and `expand` actions, but they read a separate
		// authority: a face with the Store and no graph-context projection still has
		// three working actions, and the two new ones report their own
		// unavailability at call time.
		if deps.GraphQuery == nil || deps.GraphMutation == nil {
			return false
		}
		palacegraph.Register(registry, deps.GraphQuery, deps.GraphMutation, deps.GraphContext)
		return true
	},
	palacesemantic.FamilyName: func(registry *tools.Registry, deps FamilyDeps) bool {
		if deps.Semantic == nil {
			return false
		}
		palacesemantic.Register(registry, deps.Semantic)
		return true
	},
	palaceindex.FamilyName: func(registry *tools.Registry, deps FamilyDeps) bool {
		// Index alone decides whether the family mounts. Unlike palace_crosslink,
		// whose two halves are one surface, coverage is an independent read: a face
		// with index maintenance and no coverage projection still has four working
		// actions, and the fifth reports its own unavailability at call time.
		if deps.Index == nil {
			return false
		}
		palaceindex.Register(registry, deps.Index, deps.IndexCoverage)
		return true
	},
	palacecrosslink.FamilyName: func(registry *tools.Registry, deps FamilyDeps) bool {
		// Both halves are required to MOUNT: a face that named the family and
		// got a read-only tool would list four actions and refuse two of them
		// with no way for the operator to see why from the listing. One
		// unavailable report at bring-up is the observable state.
		if deps.CrosslinkQuery == nil || deps.CrosslinkMutation == nil {
			return false
		}
		palacecrosslink.Register(registry, deps.CrosslinkQuery, deps.CrosslinkMutation)
		return true
	},
	palacerecall.FamilyName: func(registry *tools.Registry, deps FamilyDeps) bool {
		// One service backs both actions, so there is no partial mount to offer: a
		// face without it would list single and many and refuse both.
		if deps.Recall == nil {
			return false
		}
		palacerecall.Register(registry, deps.Recall)
		return true
	},
	palacemaintenance.FamilyName: func(registry *tools.Registry, deps FamilyDeps) bool {
		// The audit and the gated repair are one seam service, the same way
		// palace_crosslink's two halves are one surface: a face that got half of this
		// family would list a repair it could never run.
		if deps.Maintenance == nil {
			return false
		}
		palacemaintenance.Register(registry, deps.Maintenance)
		return true
	},
	palacesimilarity.FamilyName: func(registry *tools.Registry, deps FamilyDeps) bool {
		// One query-only service backs both reads, so there is no partial mount to
		// offer: a face without it would list neighbors and stats and refuse both.
		if deps.Similarity == nil {
			return false
		}
		palacesimilarity.Register(registry, deps.Similarity)
		return true
	},
	palacebackup.FamilyName: func(registry *tools.Registry, deps FamilyDeps) bool {
		// All five actions are one service. A face that got half of this family
		// would list a restore it could never run, or a list that could never see
		// the sets a backup made.
		if deps.Backup == nil {
			return false
		}
		palacebackup.Register(registry, deps.Backup)
		return true
	},
	palacecitations.FamilyName: func(registry *tools.Registry, deps FamilyDeps) bool {
		// All four actions are one service method over one built projection, so there
		// is no partial mount to offer: a face without it would list forward,
		// backlinks, stats and drift and refuse all four.
		if deps.Citations == nil {
			return false
		}
		palacecitations.Register(registry, deps.Citations)
		return true
	},
	palacebootstrap.FamilyName: func(registry *tools.Registry, deps FamilyDeps) bool {
		// One action, one service. A face that mounted this family nil would offer an
		// orientation call that answers nothing, and an empty orientation is the one
		// reply the scoped-bootstrap contract most insists must never be fabricated.
		if deps.Bootstrap == nil {
			return false
		}
		palacebootstrap.Register(registry, deps.Bootstrap)
		return true
	},
}
