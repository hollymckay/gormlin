package usagelog

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// History and command retries tolerate unrelated damage but refuse possible lost charges.
func TestChargeRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, damage string
		refuse       bool
	}{
		{"unrelated", "broken\n{}\n", false},
		{"malformed", "{\"charge\":\n", true},
		{"torn", `{"kind":"charge"`, true},
		{"missing evidence", "{\"kind\":\"charge\",\"charge\":{}}\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			files, err := filestore.New(root, nil)
			if err != nil {
				t.Fatal(err)
			}
			at := testRequestLine().At
			for i, id := range []seam.OpaqueID{"first", "last"} {
				when := at.AddDate(0, i*3, 0)
				if err := files.AppendJSONL(Path(when), Line{Kind: KindCharge, At: when,
					Charge: &seam.SubscriptionChargeEvidence{EvidenceID: id, CommandID: id}}); err != nil {
					t.Fatal(err)
				}
			}
			for i, damage := range []string{tc.damage, `{"kind":"request"`} {
				if err := os.WriteFile(filepath.Join(root, Path(at.AddDate(0, i+1, 0))), []byte(damage), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var output bytes.Buffer
			l := New(files, slog.New(slog.NewTextHandler(&output, nil)))
			var ids []seam.OpaqueID
			err = l.ReplayCharges(func(c seam.SubscriptionChargeEvidence) { ids = append(ids, c.EvidenceID) })
			if (err != nil) != tc.refuse || !tc.refuse && (len(ids) != 2 || ids[0] != "first" || ids[1] != "last") {
				t.Errorf("history=%v err=%v", ids, err)
			}
			if !tc.refuse && (strings.Count(output.String(), "level=WARN") != 1 || !strings.Contains(output.String(), "skipped=3") || strings.Contains(output.String(), "broken")) {
				t.Error("missing or unsafe skip summary")
			}
			line, found, err := l.FindChargeCommandID("last")
			if (err != nil) != tc.refuse || !tc.refuse && (!found || line.Charge == nil || line.Charge.EvidenceID != "last") {
				t.Errorf("lookup found=%v err=%v", found, err)
			}
		})
	}
}
