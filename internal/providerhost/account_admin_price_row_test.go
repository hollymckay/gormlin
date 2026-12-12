package providerhost

import (
	"encoding/json"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const fireworksSettings = `{"schema_version":1,"base_url":"https://api.fireworks.ai/inference/v1","display_name":"Fireworks","host_kind":"fireworks","price_source":"operator","operator_price":{"input_per_million":"0","output_per_million":"0"},"dialect":{}}`

func setRow(t *testing.T, saved json.RawMessage, model string, source seam.CompatPriceSource, in, out string) (json.RawMessage, error) {
	t.Helper()
	raw, _, err := patchCompatPrice(saved, seam.ProviderAccountUpdate{Action: seam.ProviderAccountSetPrice, Model: model,
		PriceSource: source, OperatorInputPerMillion: in, OperatorOutputPerMillion: out})
	return raw, err
}

// The 0/0 Fireworks record is replaced row by row: set a model's row, then
// remove the account-wide row, leaving every other model unpriced.
func TestPatchCompatPriceRowReplacesZeroAccountRate(t *testing.T) {
	saved := json.RawMessage(fireworksSettings)
	if err := validateAccountPriceFields(seam.ProviderAccountUpdate{Action: seam.ProviderAccountSetPrice, Model: "accounts/fireworks/models/qwen3-embedding-8b",
		PriceSource: seam.CompatPriceOperator, OperatorInputPerMillion: "0.1", OperatorOutputPerMillion: "0"}, 0); err != nil {
		t.Fatalf("row request refused: %v", err)
	}
	raw, err := setRow(t, saved, "accounts/fireworks/models/qwen3-embedding-8b", seam.CompatPriceOperator, "0.1", "0")
	if err != nil {
		t.Fatal(err)
	}
	raw, err = setRow(t, raw, seam.CompatEveryModel, seam.CompatPriceUnpriced, "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, after, err := patchCompatPrice(raw, seam.ProviderAccountUpdate{Action: seam.ProviderAccountSetPrice, Model: "x/y", PriceSource: seam.CompatPriceOperator,
		OperatorInputPerMillion: "1", OperatorOutputPerMillion: "2"})
	if err != nil {
		t.Fatal(err)
	}
	if after.OperatorPrice != nil || len(after.ModelPrices) != 2 || after.ModelPrices["accounts/fireworks/models/qwen3-embedding-8b"].InputPerMillion != "0.1" ||
		after.PriceSource != "operator" {
		t.Fatalf("settings after rows = %+v", after)
	}
	if rates := operatorRates(after); len(rates) != 2 {
		t.Fatalf("published rates = %+v, want the 2 model rows and no account-wide row", rates)
	}
	// Removing the last row leaves a remote host with no price: refused.
	raw, _ = setRow(t, raw, "accounts/fireworks/models/qwen3-embedding-8b", seam.CompatPriceUnpriced, "", "")
	if _, err := setRow(t, raw, "x/y", seam.CompatPriceUnpriced, "", ""); err == nil {
		t.Fatal("removing the last price row of a remote host was saved")
	}
}

func TestSetPriceRowRequestShape(t *testing.T) {
	bad := []seam.ProviderAccountUpdate{
		{Action: seam.ProviderAccountSetPrice, Model: "m", PriceSource: seam.CompatPriceOperator, OperatorInputPerMillion: "1"},
		{Action: seam.ProviderAccountSetPrice, Model: "m", PriceSource: seam.CompatPriceUnpriced, OperatorInputPerMillion: "1", OperatorOutputPerMillion: "1"},
		{Action: seam.ProviderAccountSetPrice, Model: "m", PriceSource: "listing"},
		{Action: seam.ProviderAccountSetPrice, Model: "has space", PriceSource: seam.CompatPriceUnpriced},
	}
	for i, r := range bad {
		if validateAccountPriceFields(r, 0) == nil {
			t.Errorf("request %d admitted: %+v", i, r)
		}
	}
}
