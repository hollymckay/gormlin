package message

import (
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/diag"
)

func field(ev diag.UnitEvent, key string) slog.Value {
	for _, f := range ev.Fields {
		if f.Key == key {
			return f.Value
		}
	}
	return slog.Value{}
}
