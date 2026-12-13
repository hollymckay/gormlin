package providerhost

import (
	"log/slog"
	"sort"
	"strings"
	"sync"

	"github.com/jeffpierce/gormlin/internal/provider/compatdialect"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// compatRouteView projects a compat route's stored settings for Admin. A route
// whose settings do not decode shows no view; the topology already reports it
// unavailable with the exact cause.
func compatRouteView(route providerconfig.Route) *seam.CompatRouteView {
	settings, err := providerconfig.DecodeCompatSettings(route.Settings)
	if err != nil {
		return nil
	}
	view := &seam.CompatRouteView{DisplayName: settings.DisplayName, HostKind: seam.CompatHostKind(settings.HostKind),
		BaseURL: settings.BaseURL, PriceSource: seam.CompatPriceSource(settings.PriceSource),
		OnThisComputer: providerconfig.CompatHostOnThisComputer(settings.BaseURL), ReadsPriceList: compatdialect.ListingStatesPrices(settings.HostKind),
		PublishedPrices: compatdialect.PublishedPriceVendor(settings.HostKind) != ""}
	if settings.OperatorPrice != nil {
		view.OperatorInputPerMillion, view.OperatorOutputPerMillion = settings.OperatorPrice.InputPerMillion, settings.OperatorPrice.OutputPerMillion
	}
	view.ModelPrices = make([]seam.CompatModelPriceView, 0, len(settings.ModelPrices))
	for model, price := range settings.ModelPrices {
		view.ModelPrices = append(view.ModelPrices, seam.CompatModelPriceView{Model: model, InputPerMillion: price.InputPerMillion, OutputPerMillion: price.OutputPerMillion})
	}
	sort.Slice(view.ModelPrices, func(i, j int) bool { return view.ModelPrices[i].Model < view.ModelPrices[j].Model })
	for _, nf := range settings.Dialect.Fields() {
		view.Dialect = append(view.Dialect, seam.CompatDialectView{Name: seam.CompatDialectName(nf.Name), State: seam.CompatDialectState(nf.Field.State), Value: nf.Field.Value})
	}
	return view
}

// logCompatAccounts is the INFO receipt for an account list read: one line per
// compat account naming its host, price source and dialect state.
func logCompatAccounts(log *slog.Logger, routes []seam.ProviderTopologyRoute) {
	if log == nil {
		return
	}
	for _, route := range routes {
		if route.Compat == nil {
			continue
		}
		known, unknown := 0, 0
		for _, f := range route.Compat.Dialect {
			if f.State == "unknown" {
				unknown++
			} else {
				known++
			}
		}
		signature := route.Compat.DisplayName + "|" + string(route.Compat.PriceSource) + "|" + string(route.Availability) + "|" + dialectSignature(route.Compat.Dialect)
		if previous, seen := compatListed.Swap(route.ID, signature); seen && previous == signature {
			continue
		}
		log.Info("openai-compat account listed", "module", "providerhost", "account_id", route.AccountID,
			"route_instance_id", route.ID, "display_name", route.Compat.DisplayName, "host_kind", route.Compat.HostKind,
			"price_source", route.Compat.PriceSource, "availability", route.Availability,
			"dialect_known_fields", known, "dialect_unknown_fields", unknown)
	}
}

// compatListed remembers the last listed state per route so a topology read
// that changes nothing does not repeat the receipt.
var compatListed sync.Map

func dialectSignature(fields []seam.CompatDialectView) string {
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		parts = append(parts, string(f.Name)+"="+string(f.State)+":"+f.Value)
	}
	return strings.Join(parts, ",")
}
